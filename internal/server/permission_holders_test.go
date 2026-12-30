package server

import (
	"testing"
)

// The forum's worker asks who handles something at a place. It needs Core's
// forum_permission_holders.
func TestPermissionHolders(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	runID := e.scalar(`SELECT id::text FROM run WHERE course_id = $1 AND code = $2`, courseID, open[4:])
	const path = "/internal/permission-holders"
	get := func(token, query string) resp { t.Helper(); return e.doInternal("GET", path+query, token, "", "") }

	// Authors hold run.write.
	ids := map[string]string{}
	for name, scope := range map[string][2]string{"run": {"run", runID}, "course": {"course", courseID}, "org": {"org", orgID},
		"platform": {"platform", ""}, "suspended": {"run", runID}} {
		ids[name] = e.onboard(e.user(name))
		e.grant(ids[name], "author", scope[0], scope[1])
	}
	e.exec(`UPDATE app_user SET status = 'suspended' WHERE id = $1`, ids["suspended"])
	// Not for the other tests, which may count on who holds what on the platform.
	t.Cleanup(func() {
		e.exec(`UPDATE role_grant SET valid_to = greatest(now(), valid_from) WHERE user_id = $1 AND scope_type = 'platform'`, ids["platform"])
	})

	for query, want := range map[string][]string{
		"&run=" + runID + "&course=" + courseID + "&org=" + orgID: {"run", "course", "org", "platform"},
		"&run=" + runID:                         {"run", "platform"},
		"&course=" + courseID + "&org=" + orgID: {"course", "org", "platform"},
		"":                                      {"platform"},
		"&run=00000000-0000-4000-8000-000000000000": {"platform"},
	} {
		r := get(forumToken, "?permission=run.write"+query)
		e.expect(r, 200, "")
		// Other tests may have left holders on the platform, so look only for these.
		got := map[string]int{}
		for _, u := range r.body["users"].([]any) {
			got[u.(string)]++
		}
		wanted := map[string]bool{}
		for _, name := range want {
			wanted[name] = true
		}
		for name, id := range ids {
			if n := got[id]; n > 1 || (n == 1) != wanted[name] {
				t.Errorf("%q: %s is there %d times, wanted %v", query, name, n, wanted[name])
			}
		}
	}

	// The other permissions that the forum checks. Nobody may hold them here.
	for _, p := range []string{"report.handle", "grievance.handle", "note.create", "note.read", "post.moderate", "infraction.record"} {
		r := get(forumToken, "?permission="+p+"&run="+runID)
		e.expect(r, 200, "")
		if _, ok := r.body["users"].([]any); !ok {
			t.Fatalf("users is no list: %s", r.raw)
		}
	}

	for _, bad := range []string{"", "?permission=", "?permission=x", "?permission=setting.update", "?permission=run.write,report.handle",
		"?permission=run.write&run=", "?permission=run.write&run=" + open, "?permission=run.write&org=x"} {
		e.expect(get(forumToken, bad), 422, "validation")
	}
	e.expect(get(searchToken, "?permission=run.write"), 403, "forbidden")
	e.expect(get(contentToken, "?permission=run.write"), 403, "forbidden")
	e.expect(get("", "?permission=run.write"), 401, "unauthenticated")
	e.expect(get(e.user("run"), "?permission=run.write"), 401, "unauthenticated")
}
