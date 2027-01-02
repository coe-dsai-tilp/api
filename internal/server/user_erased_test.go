package server

import "testing"

// An erased User addressed by someone else is 404, except to a holder of
// user.read at an Org, who is told 410 (api.md section 2).
func TestReadErasedUser(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	_, orgID := e.courseIDs(slug)

	person := func(name string) string {
		token := e.user(name)
		e.onboardMemberC(token)
		return token
	}
	orgAdmin, former, platform, stranger := person("orgadmin"), person("former"), person("padmin"), person("stranger")
	e.grantRole(orgAdmin, "org_admin", orgID)
	e.grantRole(former, "org_admin", orgID)
	e.exec(`UPDATE role_grant SET valid_to = now() WHERE user_id = $1 AND scope_type = 'org'`, e.userID(former))
	e.grantRole(platform, "platform_admin", "")

	// The erased User was never a member of the Org.
	gone := e.userID(person("gone"))
	e.exec(`UPDATE app_user SET status = 'erased', email = NULL, display_name = 'erased user', legal_name = NULL,
		date_of_birth = NULL, is_minor = NULL, apaar_abc_id = NULL, meta = '{}' WHERE id = $1`, gone)

	e.expect(e.do("GET", "/users/"+gone, orgAdmin, "", ""), 410, "user-erased")
	for _, token := range []string{former, platform, stranger} {
		e.expect(e.do("GET", "/users/"+gone, token, "", ""), 404, "not-found")
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_event WHERE action = 'user.read' AND object_id = $1`, gone); n != "0" {
		t.Fatalf("user.read events for an erased User = %s, want 0", n)
	}
}
