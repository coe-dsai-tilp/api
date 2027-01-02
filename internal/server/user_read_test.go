package server

import (
	"fmt"
	"testing"
)

// user.read at an Org reaches the members of that Org: active grants at the
// Org, or at one of its Courses or Runs.
func TestOrgScopedUserRead(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	runID := e.scalar(`SELECT id FROM run WHERE course_id = $1 AND name = 'Open'`, courseID)
	otherOrg := e.scalar(`INSERT INTO org (name, kind) VALUES ($1, 'hei') RETURNING id`, "Other "+e.tag)

	admin := e.user("orgadmin")
	e.onboardMemberC(admin)
	e.grantRole(admin, "org_admin", orgID)

	// member makes an onboarded User with one grant, and returns the id.
	member := func(name, role, scopeType, scopeID, from, to string) string {
		token := e.user(name)
		e.onboardMemberC(token)
		id := e.userID(token)
		e.exec(fmt.Sprintf(`INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, valid_from, valid_to)
			SELECT $1, id, $2, $3, now() + interval '%s', %s FROM role WHERE name = $4`, from, to),
			id, scopeType, scopeID, role)
		return id
	}
	ago, never := "-2 days", "NULL"
	readable := map[string]string{
		"org member":    member("inorg", "org_admin", "org", orgID, ago, never),
		"course member": member("incourse", "author", "course", courseID, ago, never),
		"run member":    member("inrun", "learner", "run", runID, ago, never),
	}
	hidden := map[string]string{
		"ended":     member("ended", "learner", "run", runID, ago, "now() - interval '1 day'"),
		"not begun": member("future", "learner", "run", runID, "2 days", never),
		"other org": member("elsewhere", "org_admin", "org", otherOrg, ago, never),
	}

	for name, id := range readable {
		if r := e.do("GET", "/users/"+id, admin, "", ""); r.status != 200 {
			t.Errorf("%s: GET = %d, want 200", name, r.status)
		}
	}
	for name, id := range hidden {
		if r := e.do("GET", "/users/"+id, admin, "", ""); r.status != 404 {
			t.Errorf("%s: GET = %d, want 404", name, r.status)
		}
	}
	// A member without user.read reads nobody.
	e.expect(e.do("GET", "/users/"+readable["run member"], e.user("incourse"), "", ""), 404, "not-found")

	// Lookup gives the legal name of members only.
	ids := ""
	for _, m := range []map[string]string{readable, hidden} {
		for _, id := range m {
			ids += fmt.Sprintf("%q,", id)
		}
	}
	r := e.do("POST", "/users/lookup", admin, "application/json", `{"ids": [`+ids[:len(ids)-1]+`]}`)
	e.expect(r, 200, "")
	named := map[string]bool{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		named[m["id"].(string)] = m["name"] != nil
	}
	for name, id := range readable {
		if !named[id] {
			t.Errorf("%s: no name in lookup", name)
		}
	}
	for name, id := range hidden {
		if named[id] {
			t.Errorf("%s: name in lookup", name)
		}
	}
	// Ended and future grants are still grants the admin may read, so those
	// two stay listed, without a name. The other Org's member does not.
	for name, want := range map[string]bool{"ended": true, "not begun": true, "other org": false} {
		if _, got := named[hidden[name]]; got != want {
			t.Errorf("%s: listed = %v, want %v", name, got, want)
		}
	}
}
