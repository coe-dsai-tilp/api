package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// granter gives an org admin, and a function that gives a person roles at a
// Course of that Org. extra is more of the body, such as the dates.
func (e *env) granter() func(user, roles, extra string) resp {
	e.t.Helper()
	slug, _, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	admin := e.user("granter")
	e.onboardMemberC(admin)
	e.grantRole(admin, "org_admin", e.scalar(`SELECT org_id::text FROM course WHERE id = $1`, courseID))
	return func(user, roles, extra string) resp {
		return e.do("POST", "/role-grants", admin, "application/json",
			fmt.Sprintf(`{"user": %q, "roles": [%s], "scope": {"type": "course", "id": %q}%s}`, user, roles, courseID, extra))
	}
}

func (e *env) person(name string) string {
	e.t.Helper()
	u := e.user(name)
	e.onboardMemberC(u)
	return e.userID(u)
}

// wantGrants compares the roles of all the User's grants at a Course, and the
// number of their role.grant AuditEvents.
func (e *env) wantGrants(user, want string) {
	e.t.Helper()
	got := e.scalar(`SELECT coalesce(string_agg(r.name, ' ' ORDER BY r.name), '') FROM role_grant g JOIN role r ON r.id = g.role_id
		WHERE g.user_id = $1 AND g.scope_type = 'course'`, user)
	if got != want {
		e.t.Fatalf("grants = %q, want %q", got, want)
	}
	events := e.scalar(`SELECT count(*)::text FROM audit_event WHERE action = 'role.grant' AND detail ->> 'scope_type' = 'course' AND detail ->> 'user' = $1`, user)
	if n := fmt.Sprint(len(strings.Fields(want))); events != n {
		e.t.Fatalf("events = %s, want %s", events, n)
	}
}

func TestRoleAlreadyHeld(t *testing.T) {
	e := setup(t)
	give := e.granter()
	u := e.person("held")

	e.expect(give(u, `"author"`, ""), 201, "")
	r := give(u, `"author"`, "")
	e.expect(r, 409, "role-already-held")
	if r.body["role"] != "author" {
		t.Fatalf("role: %s", r.raw)
	}
	// All or nothing: the new role is not given either.
	e.expect(give(u, `"course_moderator", "author"`, ""), 409, "role-already-held")
	e.expect(give(u, `"author"`, `, "valid_to": "2099-01-01T00:00:00+05:30"`), 409, "role-already-held")
	e.wantGrants(u, "author")
	// Another role is no matter.
	e.expect(give(u, `"course_moderator"`, ""), 201, "")

	twice := e.person("twice")
	e.expect(give(twice, `"author", "author"`, ""), 422, "validation")
	e.wantGrants(twice, "")
}

// A grant with an end date may be renewed from that date, and not before.
func TestRoleHeldForSomeTime(t *testing.T) {
	e := setup(t)
	give := e.granter()
	u := e.person("dated")
	at := func(days int) string {
		return time.Now().AddDate(0, 0, days).Truncate(time.Second).Format(time.RFC3339)
	}
	end := at(10)

	e.expect(give(u, `"author"`, fmt.Sprintf(`, "valid_to": %q`, end)), 201, "")
	e.expect(give(u, `"author"`, ""), 409, "role-already-held")
	e.expect(give(u, `"author"`, fmt.Sprintf(`, "valid_from": %q, "valid_to": %q`, at(9), at(20))), 409, "role-already-held")
	e.expect(give(u, `"author"`, fmt.Sprintf(`, "valid_from": %q`, end)), 201, "")
	e.wantGrants(u, "author author")
}

func TestRoleGivenAgainAfterItEnded(t *testing.T) {
	e := setup(t)
	give := e.granter()
	u := e.person("again")
	ended := func(from string) {
		e.exec(`UPDATE role_grant SET valid_to = greatest(now(), valid_from) WHERE user_id = $1 AND scope_type = 'course' AND valid_to IS NULL`, u)
		e.expect(give(u, `"author"`, from), 201, "")
	}
	e.expect(give(u, `"author"`, ""), 201, "")
	ended("")
	// One that was ended before it began never was in force.
	ended(fmt.Sprintf(`, "valid_from": %q`, time.Now().AddDate(0, 0, 5).Format(time.RFC3339)))
	ended("")
	e.wantGrants(u, "author author author author")
}

// Of requests at the same moment, one gives the role. With an end date no rule
// in the database helps.
func TestRoleGivenAtOnce(t *testing.T) {
	e := setup(t)
	give := e.granter()
	for name, extra := range map[string]string{"open": "", "dated": `, "valid_to": "2099-01-01T00:00:00+05:30"`} {
		u := e.person("once" + name)
		got := make([]resp, 8)
		var wg sync.WaitGroup
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i] = give(u, `"author"`, extra)
			}()
		}
		wg.Wait()
		created := 0
		for _, r := range got {
			if r.status == 201 {
				created++
			} else {
				e.expect(r, 409, "role-already-held")
			}
		}
		if created != 1 {
			t.Fatalf("%s: %d created, want 1", name, created)
		}
		e.wantGrants(u, "author")
	}
}
