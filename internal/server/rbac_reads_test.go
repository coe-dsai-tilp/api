package server

import (
	"fmt"
	"testing"
)

// A course moderator may give the learner role, so finds the person by email.
func TestCourseModeratorFindsUser(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	mod, plain, person := e.user("mod"), e.user("plain"), e.user("person")
	for _, u := range []string{mod, plain, person} {
		e.onboardMemberC(u)
	}
	e.grant(e.userID(mod), "course_moderator", "course", courseID)
	id := e.userID(person)
	body := fmt.Sprintf(`{"email": %q}`, e.scalar(`SELECT upper(email) FROM app_user WHERE id = $1`, id))

	r := e.do("POST", "/users/search", mod, "application/json", body)
	e.expect(r, 200, "")
	if r.body["id"] != id || r.body["name"] == nil || len(r.body) != 2 {
		t.Fatalf("search: %s", r.raw)
	}
	e.expect(e.do("POST", "/users/search", plain, "application/json", body), 403, "forbidden")
	// Finding someone does not open their profile.
	e.expect(e.do("GET", "/users/"+id, mod, "", ""), 404, "not-found")
}

// A changed privacy notice reaches every User.
func TestConsentNoticeChangeIsAnnounced(t *testing.T) {
	e := setup(t)
	admin, learner := e.user("admin"), e.user("learner")
	e.onboardMemberC(admin)
	e.onboardMemberC(learner)
	e.grantRole(admin, "platform_admin", "")
	old := e.scalar(`SELECT value::text FROM platform_setting WHERE key = 'consent_notices'`)
	t.Cleanup(func() { e.exec(`UPDATE platform_setting SET value = $1::jsonb WHERE key = 'consent_notices'`, old) })

	r := e.do("GET", "/settings/consent_notices", admin, "", "")
	e.expect(r, 200, "")
	next := e.scalar(`SELECT jsonb_set($1::jsonb, '{0,notice_version}', to_jsonb($2::text))::text`, old, "https://example.org/"+e.tag)
	e.expect(e.do("PUT", "/settings/consent_notices", admin, "application/json", `{"value": `+next+`}`, "If-Match", r.header.Get("ETag")), 200, "")
	if n := e.scalar(`SELECT count(*)::text FROM notice WHERE user_id = $1 AND kind = 'consent' AND text LIKE 'The privacy notice for%'`, e.userID(learner)); n != "1" {
		t.Fatalf("notices = %s, want 1", n)
	}
}
