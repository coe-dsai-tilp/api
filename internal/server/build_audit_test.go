package server

import (
	"fmt"
	"testing"
)

// The audit actions of the builds and of POST /orgs (M31, M37). A build's
// object is the thing it changes, the Run or the Course, with the Job id in
// detail. There is no job object type in api.md.
func TestBuildAndOrgAudit(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	runID := e.scalar(`SELECT id FROM run WHERE course_id = $1 AND name = 'Open'`, courseID)

	staff := e.user("staff")
	e.onboardMemberC(staff)
	role := "builder_" + e.tag
	e.exec(`INSERT INTO role (name, permissions) VALUES ($1, '["revision.append", "qb.write", "org.create"]')`, role)
	e.grantRole(staff, role, "")
	e.grantRole(staff, "log_auditor", "")
	uid := e.userID(staff)

	// find returns the one event of the action on the object.
	find := func(action, objectType, objectID string) map[string]any {
		t.Helper()
		r := e.do("POST", "/audit-events/search", staff, "application/json",
			fmt.Sprintf(`{"filter": {"action": %q, "object_type": %q, "object_id": %q}}`, action, objectType, objectID))
		e.expect(r, 200, "")
		items := r.body["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("%s events = %d, want 1: %s", action, len(items), r.raw)
		}
		return items[0].(map[string]any)
	}

	r := e.do("POST", "/orgs", staff, "application/json", fmt.Sprintf(`{"name": "New %s", "kind": "hei"}`, e.tag))
	e.expect(r, 201, "")
	find("org.create", "org", r.body["id"].(string))

	r = e.do("POST", "/runs/"+open+"/revisions", staff, "application/json", `{"kind": "forge", "source_commit": "abc"}`)
	e.expect(r, 202, "")
	job := r.body["id"]
	if d := find("revision.build", "run", runID)["detail"].(map[string]any); d["job"] != job {
		t.Fatalf("revision.build detail: %v", d)
	}

	uploadID := e.scalar(`INSERT INTO upload (id, created_by, course_id, s3_key, s3_upload_id, size_bytes, sha256,
			part_size, parts_total, expires_at, status)
		VALUES (gen_random_uuid(), $1, $2, $3, 'u', 1, repeat('a', 64), 8388608, 1, now() + interval '1 day', 'complete')
		RETURNING id`, uid, courseID, "qb/"+e.tag)
	r = e.do("POST", "/courses/"+slug+"/question-bank/versions", staff, "application/json",
		fmt.Sprintf(`{"upload_id": %q}`, uploadID))
	e.expect(r, 202, "")
	job = r.body["id"]
	if d := find("qb.build", "course", courseID)["detail"].(map[string]any); d["job"] != job {
		t.Fatalf("qb.build detail: %v", d)
	}
}
