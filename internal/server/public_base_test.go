package server

import (
	"fmt"
	"strings"
	"testing"
)

// public_base is returned only when the public copy holds something (L17,
// api.md flow 3): all but hidden items for open and audience all, teaser and
// preview items for preview and audience all, else teaser items only.
func TestPublicBaseFollowsPublicCopy(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	code := strings.Split(open, "-")[0]

	for i, c := range []struct {
		name, status, mode, audience, flags string
		want                                bool
	}{
		{"closed with a teaser", "enrolling", "closed", "", `{"teaser": true}`, true},
		{"run_auditor with a teaser", "enrolling", "open", "run_auditor", `{"teaser": true}`, true},
		{"closed, preview item only", "enrolling", "closed", "", `{"preview": true}`, false},
		{"closed, hidden teaser", "enrolling", "closed", "", `{"teaser": true, "hidden": true}`, false},
		{"draft with a teaser", "draft", "closed", "", `{"teaser": true}`, false},
		{"open to all", "enrolling", "open", "all", `{}`, true},
		{"open to all, all hidden", "enrolling", "open", "all", `{"hidden": true}`, false},
		{"preview with a preview item", "enrolling", "preview", "all", `{"preview": true}`, true},
		{"preview with a teaser", "enrolling", "preview", "all", `{"teaser": true}`, true},
		{"preview with neither", "enrolling", "preview", "all", `{}`, false},
	} {
		item := fmt.Sprintf("%s-%03d-01", code, i+4)
		// A second manifest entry, a teaser that is not in item_ids, is not
		// part of the revision and counts for nothing.
		revs := fmt.Sprintf(`[{"rev_no": 1, "item_ids": [%q], "manifest": {"items": [
			{"item_id": %q, "path": "a/", "flags": %s},
			{"item_id": "gone", "path": "b/", "flags": {"teaser": true}}]}}]`, item, item, c.flags)
		runID := e.scalar(`INSERT INTO run (course_id, org_id, code, name, status, starts_at, ends_at,
			enrol_opens_at, enrol_closes_at, access_mode, access_audience, revisions, current_rev)
			SELECT id, org_id, $2, $3, $4, now() + interval '5 days', now() + interval '50 days',
			       now() - interval '1 day', now() + interval '10 days', $5, nullif($6, ''), $7::jsonb, 1
			  FROM course WHERE id = $1 RETURNING id`,
			courseID, fmt.Sprintf("%03d", i+4), c.name, c.status, c.mode, c.audience, revs)

		var want any
		if c.want {
			want = "https://cdn.test/public/runs/" + runID + "/1/"
		}
		// A draft is seen only by staff.
		token := ""
		if c.status == "draft" {
			token = e.user("staff")
			e.onboardMemberC(token)
			e.grantRole(token, "platform_admin", "")
		}
		r := e.do("GET", "/runs/"+runID, token, "", "")
		e.expect(r, 200, "")
		if r.body["public_base"] != want {
			t.Errorf("%s: public_base = %v, want %v", c.name, r.body["public_base"], want)
		}
	}
}
