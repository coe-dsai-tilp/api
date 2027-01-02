package server

import (
	"fmt"
	"strings"
	"testing"
)

// A schedule revision changes no files, so the public copy stays where the
// revision it copies put it. Revision 1 is tried with and without s3_prefix.
func TestScheduleKeepsPublicCopy(t *testing.T) {
	for name, prefix := range map[string]string{"with prefix": `"s3_prefix": "runs/x/1/",`, "without prefix": ""} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			slug, open, _, _ := e.fixtures()
			courseID, _ := e.courseIDs(slug)
			code := strings.Split(open, "-")[0]
			item := code + "-004-01"
			var runID string
			runID = e.scalar(`INSERT INTO run (course_id, org_id, code, name, status, starts_at, ends_at,
				enrol_opens_at, enrol_closes_at, access_mode, access_audience, revisions, current_rev)
				SELECT id, org_id, '004', 'Public', 'enrolling', now() + interval '5 days', now() + interval '50 days',
				       now() - interval '1 day', now() + interval '10 days', 'open', 'all', $2::jsonb, 1
				  FROM course WHERE id = $1 RETURNING id`, courseID,
				fmt.Sprintf(`[{"rev_no": 1, %s "item_ids": [%q], "schedule": {},
				  "manifest": {"items": [{"item_id": %q, "path": "intro/", "flags": {}}]}}]`, prefix, item, item))

			author := e.user("author")
			e.onboardMemberC(author)
			role := "scheduler_" + e.tag
			e.exec(`INSERT INTO role (name, permissions) VALUES ($1, '["revision.append"]')`, role)
			e.grantRole(author, role, "")

			// The first revision's copy, before and after two schedule patches.
			dir := "/public/runs/" + runID + "/1/"
			if prefix != "" {
				dir = "/public/runs/x/1/"
			}
			check := func() {
				t.Helper()
				r := e.do("GET", "/runs/"+runID, "", "", "")
				e.expect(r, 200, "")
				if r.body["public_base"] != "https://cdn.test"+dir {
					t.Fatalf("public_base = %v, want %s", r.body["public_base"], dir)
				}
				r = e.do("GET", "/runs/"+runID+"/items/"+item, "", "", "")
				e.expect(r, 200, "")
				if href := r.body["read"].(map[string]any)["href"]; href != "https://cdn.test"+dir+"intro/index.html" {
					t.Fatalf("href = %v, want %s", href, dir)
				}
			}
			check()
			for _, rev := range []float64{2, 3} {
				r := e.do("POST", "/runs/"+runID+"/revisions", author, "application/json",
					fmt.Sprintf(`{"kind": "schedule", "schedule": {%q: {"starts_at": "2027-01-01T00:00:00+05:30"}}}`, item))
				e.expect(r, 201, "")
				if r.body["rev_no"] != rev {
					t.Fatalf("rev_no = %v, want %v", r.body["rev_no"], rev)
				}
				check()
			}
		})
	}
}
