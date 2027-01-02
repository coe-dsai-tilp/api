package server

import (
	"fmt"
	"testing"
	"time"
)

// A change of who may use a Run's repository queues repo.sync_access (M15,
// api.md, Forge). The worker that runs the Job is not built.
func TestRepoSyncQueued(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	runID := e.scalar(`SELECT id FROM run WHERE course_id = $1 AND name = 'Open'`, courseID)

	admin, padmin := e.user("orgadmin"), e.user("padmin")
	e.onboardMemberC(admin)
	e.onboardMemberC(padmin)
	e.grantRole(admin, "org_admin", orgID)
	e.grantRole(padmin, "platform_admin", "")
	who := e.user("member")
	e.onboardMemberC(who)
	uid := e.userID(who)

	jobsFor := func(column, id string) string {
		return e.scalar(`SELECT count(*)::text FROM job WHERE kind = 'repo.sync_access' AND params ->> $1 = $2`, column, id)
	}
	want := func(column, id, n, after string) {
		t.Helper()
		if got := jobsFor(column, id); got != n {
			t.Fatalf("after %s: jobs = %s, want %s", after, got, n)
		}
	}
	grant := func(role, scopeType, scopeID string) string {
		t.Helper()
		r := e.do("POST", "/role-grants", admin, "application/json",
			fmt.Sprintf(`{"user": %q, "roles": [%q], "scope": {"type": %q, "id": %q}}`, uid, role, scopeType, scopeID))
		e.expect(r, 201, "")
		return e.scalar(`SELECT g.id FROM role_grant g JOIN role ro ON ro.id = g.role_id
			WHERE g.user_id = $1 AND ro.name = $2 ORDER BY g.created_at DESC LIMIT 1`, uid, role)
	}
	end := func(id string) {
		t.Helper()
		e.expect(e.do("POST", "/role-grants/"+id+"/end", admin, "application/json", `{"reason": "done"}`), 200, "")
	}

	// A role with neither run.write nor repo.read changes nothing.
	end(grant("learner", "run", runID))
	want("user", uid, "0", "a learner grant")

	author := grant("author", "course", courseID)
	want("user", uid, "1", "an author grant")
	end(author)
	want("user", uid, "2", "ending it")
	grant("repo_reader", "run", runID)
	want("user", uid, "3", "a repo_reader grant")

	e.expect(e.do("POST", "/users/"+uid+"/suspend", padmin, "application/json", `{"reason": "x"}`), 200, "")
	want("user", uid, "4", "suspend")
	e.expect(e.do("POST", "/users/"+uid+"/unsuspend", padmin, "application/json", `{"reason": "x"}`), 200, "")
	want("user", uid, "5", "unsuspend")

	// A date change that closes the Run, and then archive, which keeps it
	// read-only and so queues nothing more.
	tag := e.do("GET", "/runs/"+runID, admin, "", "").header.Get("ETag")
	body := fmt.Sprintf(`{"starts_at": %q, "ends_at": %q, "enrol_opens_at": %q, "enrol_closes_at": %q}`,
		ts(-48*time.Hour), ts(-time.Hour), ts(-96*time.Hour), ts(-72*time.Hour))
	r := e.do("PATCH", "/runs/"+runID, admin, mergePatch, body, "If-Match", tag)
	e.expect(r, 200, "")
	if r.body["status"] != "closed" {
		t.Fatalf("status = %v, want closed", r.body["status"])
	}
	want("run", runID, "1", "closing")
	e.expect(e.do("POST", "/runs/"+runID+"/archive", admin, "", ""), 200, "")
	want("run", runID, "1", "archive of a closed Run")
}
