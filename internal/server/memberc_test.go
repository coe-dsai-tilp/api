package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Member C endpoints (api.md sections 5.1, 5.2, 5.3): consents, notices,
// erasure, user administration, roles and grants, org/course writes and
// catalogue search. These run against a migrated TEST_DATABASE_URL database.

func (e *env) consentNotices() []map[string]any {
	var raw []byte
	if err := e.pool.QueryRow(context.Background(),
		`SELECT value FROM platform_setting WHERE key = 'consent_notices'`).Scan(&raw); err != nil {
		return nil
	}
	var notices []map[string]any
	_ = json.Unmarshal(raw, &notices)
	return notices
}

func (e *env) onboardMemberC(token string) resp {
	e.expect(e.do("GET", "/users/me", token, "", ""), 200, "")
	var cs []string
	for _, n := range e.consentNotices() {
		if n["required"] == true {
			cs = append(cs, fmt.Sprintf(`{"purpose": %q, "action": "grant", "notice_version": %q, "notice_sha256": %q}`,
				n["purpose"], n["notice_version"], n["notice_sha256"]))
		}
	}
	body := `{"date_of_birth": "2001-02-03", "consents": [` + strings.Join(cs, ",") + `]}`
	r := e.do("POST", "/users/me/onboarding", token, "application/json", body)
	e.expect(r, 200, "")
	return r
}

// grantRole gives token a platform-scope (or org-scope, when orgID is set)
// grant of the named role, directly in the database.
func (e *env) grantRole(token, role, orgID string) {
	uid := e.userID(token)
	scopeType, scopeID := "platform", "NULL"
	if orgID != "" {
		scopeType, scopeID = "org", "'"+orgID+"'"
	}
	e.exec(fmt.Sprintf(`
		INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, granted_by)
		SELECT '%s', id, '%s', %s, NULL FROM role WHERE name = '%s'`, uid, scopeType, scopeID, role))
}

func (e *env) noticeFor(token string) string {
	var id string
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO notice (user_id, kind, text) VALUES ($1, 'account', 'hello') RETURNING id`,
		e.userID(token)).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestMemberCConsentsNoticesErasure(t *testing.T) {
	e := setup(t)
<<<<<<< HEAD
	// A bare test database has no notices; this test needs them.
	e.exec(`INSERT INTO platform_setting (key, value) VALUES ('consent_notices', '[
		{"purpose":"platform_use","required":true,"language":"en","notice_version":"https://example.org/p","notice_sha256":"1111111111111111111111111111111111111111111111111111111111111111"},
		{"purpose":"marketing","required":false,"language":"en","notice_version":"https://example.org/m","notice_sha256":"2222222222222222222222222222222222222222222222222222222222222222"}]')
		ON CONFLICT (key) DO NOTHING`)
=======
	// Keep this integration test self-contained on a freshly migrated database.
	e.exec(`INSERT INTO platform_setting (key, value) VALUES
		('consent_notices', $1::jsonb)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		`[{"purpose":"platform_use","required":true,"language":"en","notice_version":"https://example.test/platform.md","notice_sha256":"1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a7988"},
		  {"purpose":"marketing","required":false,"language":"en","notice_version":"https://example.test/marketing.md","notice_sha256":"2f2e3d4c5b6a79881f2e3d4c5b6a79882f2e3d4c5b6a79881f2e3d4c5b6a7988"}]`)
>>>>>>> 19b169b (24 bugs rectified)
	token := e.user("consenter")
	r := e.onboardMemberC(token)
	uid := r.body["id"].(string)

	// State: platform_use granted at on-boarding.
	r = e.do("GET", "/users/me/consents", token, "", "")
	e.expect(r, 200, "")
	state := r.body["state"].([]any)
	found := false
	for _, s := range state {
		m := s.(map[string]any)
		if m["purpose"] == "platform_use" && m["granted"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("platform_use not granted in state: %s", r.raw)
	}

	// Withdrawing platform_use here is an error; it is erasure.
	var plat map[string]any
	var marketing map[string]any
	for _, n := range e.consentNotices() {
		if n["purpose"] == "platform_use" {
			plat = n
		}
		if n["purpose"] == "marketing" {
			marketing = n
		}
	}
	if plat != nil {
		body := fmt.Sprintf(`{"purpose":"platform_use","action":"withdraw","notice_version":%q,"notice_sha256":%q}`,
			plat["notice_version"], plat["notice_sha256"])
		e.expect(e.do("POST", "/users/me/consents", token, "application/json", body), 422, "validation")
	}
	if marketing != nil {
		good := fmt.Sprintf(`{"purpose":"marketing","action":"grant","notice_version":%q,"notice_sha256":%q}`,
			marketing["notice_version"], marketing["notice_sha256"])
		r = e.do("POST", "/users/me/consents", token, "application/json", good)
		e.expect(r, 201, "")
		if r.body["purpose"] != "marketing" {
			t.Fatalf("consent row: %s", r.raw)
		}
		bad := fmt.Sprintf(`{"purpose":"marketing","action":"grant","notice_version":%q,"notice_sha256":"%s"}`,
			marketing["notice_version"], strings.Repeat("0", 64))
		e.expect(e.do("POST", "/users/me/consents", token, "application/json", bad), 422, "validation")
	}

	// Notices: list, mark read, other user's notice is hidden.
	nid := e.noticeFor(token)
	r = e.do("GET", "/users/me/notices", token, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, nid) {
		t.Fatalf("notice not listed: %s", r.raw)
	}
	e.expect(e.do("POST", "/users/me/notices/"+nid+"/read", token, "application/json", `{}`), 204, "")
	r = e.do("GET", "/users/me/notices", token, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, nid) || !strings.Contains(r.raw, `"read_at":"`) {
		t.Fatalf("notice not marked read: %s", r.raw)
	}
	other := e.user("othernotice")
	e.onboardMemberC(other)
	e.expect(e.do("POST", "/users/me/notices/"+nid+"/read", other, "application/json", `{}`), 404, "not-found")
	_ = uid

	// Erasure: confirm required, then 202 Job and erasure_pending.
	e.expect(e.do("POST", "/users/me/erasure", token, "application/json", `{"confirm_irreversible":false}`), 422, "validation")
	r = e.do("POST", "/users/me/erasure", token, "application/json", `{"confirm_irreversible":true}`)
	e.expect(r, 202, "")
	if r.body["kind"] != "user.erasure" {
		t.Fatalf("erasure job: %s", r.raw)
	}
	var status string
	if err := e.pool.QueryRow(context.Background(), `SELECT status FROM app_user WHERE id = $1`, uid).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "erasure_pending" {
		t.Fatalf("status = %q, want erasure_pending", status)
	}
	e.expect(e.do("POST", "/users/me/erasure", token, "application/json", `{"confirm_irreversible":true}`), 409, "invalid-transition")
}

func TestMemberCUserAdmin(t *testing.T) {
	e := setup(t)
	admin := e.user("admin")
	e.onboardMemberC(admin)
	e.grantRole(admin, "platform_admin", "")
	target := e.user("target")
	tr := e.onboardMemberC(target)
	targetID := tr.body["id"].(string)
	email := tr.body["email"].(string)
	plain := e.user("plainlook")
	e.onboardMemberC(plain)

	// Read another User.
	e.expect(e.do("GET", "/users/"+targetID, admin, "", ""), 200, "")
	e.expect(e.do("GET", "/users/"+targetID, plain, "", ""), 404, "not-found")
	e.expect(e.do("GET", "/users/not-a-uuid", admin, "", ""), 404, "not-found")

	// Search by exact email, case-insensitive.
	r := e.do("POST", "/users/search", admin, "application/json", fmt.Sprintf(`{"email":%q}`, strings.ToUpper(email)))
	e.expect(r, 200, "")
	if r.body["id"] != targetID {
		t.Fatalf("search: %s", r.raw)
	}
	e.expect(e.do("POST", "/users/search", admin, "application/json", `{"email":"nobody@example.ac.in"}`), 404, "not-found")

	// Lookup: admin sees the legal name, a plain user sees nothing.
	r = e.do("POST", "/users/lookup", admin, "application/json", fmt.Sprintf(`{"ids":[%q]}`, targetID))
	e.expect(r, 200, "")
	items := r.body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] == nil {
		t.Fatalf("admin lookup: %s", r.raw)
	}
	r = e.do("POST", "/users/lookup", plain, "application/json", fmt.Sprintf(`{"ids":[%q]}`, targetID))
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 0 {
		t.Fatalf("plain lookup should be empty: %s", r.raw)
	}

	// Suspend and unsuspend.
	e.expect(e.do("POST", "/users/"+targetID+"/suspend", plain, "application/json", `{"reason":"x"}`), 404, "not-found")
	r = e.do("POST", "/users/"+targetID+"/suspend", admin, "application/json", `{"reason":"Repeated abuse"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "suspended" {
		t.Fatalf("suspend: %s", r.raw)
	}
	e.expect(e.do("POST", "/users/"+targetID+"/suspend", admin, "application/json", `{"reason":"again"}`), 409, "invalid-transition")
	r = e.do("POST", "/users/"+targetID+"/unsuspend", admin, "application/json", `{"reason":"cleared"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "active" {
		t.Fatalf("unsuspend: %s", r.raw)
	}

	// Identity correction audits old/new and notices the User.
	e.expect(e.do("POST", "/users/"+targetID+"/identity-correction", admin, "application/json", `{"reason":"x"}`), 422, "validation")
	r = e.do("POST", "/users/"+targetID+"/identity-correction", admin, "application/json",
		`{"legal_name":"Corrected Name","reason":"Spelling checked"}`)
	e.expect(r, 200, "")
	if r.body["legal_name"] != "Corrected Name" {
		t.Fatalf("correction: %s", r.raw)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_event WHERE object_id = $1 AND action = 'user.identity_correct'`, targetID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("identity_correct audits = %d, want 1", n)
	}
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM notice WHERE user_id = $1 AND kind = 'account'`, targetID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatal("no account notice for identity correction")
	}
}

func TestMemberCRolesGrants(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	admin := e.user("roleadmin")
	e.onboardMemberC(admin)
	e.grantRole(admin, "platform_admin", "")
	// platform_admin has role.update but not role.grant:author/learner;
	// org_admin at platform scope carries those.
	e.grantRole(admin, "org_admin", "")
	target := e.user("grantee")
	tr := e.onboardMemberC(target)
	targetID := tr.body["id"].(string)
	plain := e.user("plainrole")
	e.onboardMemberC(plain)

	// Roles. The name carries the run tag so reruns on a shared test
	// database do not collide with an earlier run's role.
	roleName := "teaching_assistant_" + e.tag
	bogusPerm := fmt.Sprintf(`{"name":"bogus_role_%s","permissions":["bogus.perm"]}`, e.tag)
	createMsg := func(perms string) string {
		return fmt.Sprintf(`{"name":%q,"permissions":%s}`, roleName, perms)
	}
	r := e.do("POST", "/roles", admin, "application/json", createMsg(`["content.read"]`))
	e.expect(r, 201, "")
	e.expect(e.do("POST", "/roles", admin, "application/json", createMsg(`[]`)), 422, "validation")
	e.expect(e.do("POST", "/roles", admin, "application/json", bogusPerm), 422, "validation")
	e.expect(e.do("POST", "/roles", plain, "application/json",
		fmt.Sprintf(`{"name":"sneaky_role_%s","permissions":["content.read"]}`, e.tag)), 403, "forbidden")
	r = e.do("GET", "/roles/"+roleName, plain, "", "")
	e.expect(r, 200, "")
	etag := r.header.Get("ETag")
	if etag == "" {
		t.Fatalf("role ETag missing: %s", r.raw)
	}
	e.expect(e.do("PUT", "/roles/"+roleName, admin, "application/json",
		`{"permissions":["content.read","role.read"]}`), 428, "precondition-required")
	e.expect(e.do("PUT", "/roles/"+roleName, admin, "application/json",
		`{"permissions":["content.read","role.read"]}`, "If-Match", `"stale"`), 412, "precondition-failed")
	r = e.do("PUT", "/roles/"+roleName, admin, "application/json",
		`{"permissions":["content.read","role.read"]}`, "If-Match", etag)
	e.expect(r, 200, "")
	if len(r.body["permissions"].([]any)) != 2 {
		t.Fatalf("replaced permissions: %s", r.raw)
	}

	// Grants: author at course scope.
	r = e.do("POST", "/role-grants", admin, "application/json",
		fmt.Sprintf(`{"user":%q,"roles":["author"],"scope":{"type":"course","id":%q}}`, targetID, slug))
	e.expect(r, 201, "")
	// 201 returns a bare array; e.do decodes into resp.body only for objects,
	// so check the raw text instead.
	if !strings.Contains(r.raw, `"role":"author"`) || !strings.Contains(r.raw, `"short":"`+slug+`"`) {
		t.Fatalf("grant create: %s", r.raw)
	}
	// Learner at course scope is refused.
	e.expect(e.do("POST", "/role-grants", admin, "application/json",
		fmt.Sprintf(`{"user":%q,"roles":["learner"],"scope":{"type":"course","id":%q}}`, targetID, slug)), 422, "validation")
	// A plain user may not grant.
	e.expect(e.do("POST", "/role-grants", plain, "application/json",
		fmt.Sprintf(`{"user":%q,"roles":["author"],"scope":{"type":"course","id":%q}}`, targetID, slug)), 403, "forbidden")

	// Learner at run scope makes the Enrolment (source admin).
	r = e.do("POST", "/role-grants", admin, "application/json",
		fmt.Sprintf(`{"user":%q,"roles":["learner"],"scope":{"type":"run","id":%q}}`, targetID, open))
	e.expect(r, 201, "")
	var enrolStatus, source string
	if err := e.pool.QueryRow(context.Background(), `
		SELECT e.status, e.source FROM enrolment e JOIN run ru ON ru.id = e.run_id
		 WHERE e.user_id = $1 AND ru.code = '001' AND ru.course_id = (SELECT id FROM course WHERE slug = $2)`,
		targetID, slug).Scan(&enrolStatus, &source); err != nil {
		t.Fatal(err)
	}
	if enrolStatus != "enrolled" || source != "admin" {
		t.Fatalf("learner enrolment = %s/%s, want enrolled/admin", enrolStatus, source)
	}
	e.expect(e.do("POST", "/role-grants", admin, "application/json",
		fmt.Sprintf(`{"user":%q,"roles":["learner"],"scope":{"type":"run","id":%q}}`, targetID, open)), 409, "already-enrolled")

	// Read back: own grant for the target, hidden for a stranger.
	var gid string
	if err := e.pool.QueryRow(context.Background(), `
		SELECT g.id FROM role_grant g JOIN role r ON r.id = g.role_id
		 WHERE g.user_id = $1 AND r.name = 'learner'`, targetID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	e.expect(e.do("GET", "/role-grants/"+gid, target, "", ""), 200, "")
	e.expect(e.do("GET", "/role-grants/"+gid, plain, "", ""), 404, "not-found")
	r = e.do("GET", "/role-grants?user="+targetID, admin, "", "")
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) < 2 {
		t.Fatalf("list grants: %s", r.raw)
	}
	r = e.do("POST", "/role-grants/search", admin, "application/json",
		fmt.Sprintf(`{"filter":{"role":"learner","user":%q}}`, targetID))
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 1 {
		t.Fatalf("search grants: %s", r.raw)
	}

	// Ending the learner grant removes the Enrolment; ending again conflicts.
	r = e.do("POST", "/role-grants/"+gid+"/end", admin, "application/json", `{"reason":"removed by moderator"}`)
	e.expect(r, 200, "")
	if r.body["valid_to"] == nil {
		t.Fatalf("ended grant: %s", r.raw)
	}
	if err := e.pool.QueryRow(context.Background(), `SELECT status FROM enrolment WHERE user_id = $1`, targetID).Scan(&enrolStatus); err != nil {
		t.Fatal(err)
	}
	if enrolStatus != "removed" {
		t.Fatalf("enrolment after grant end = %q, want removed", enrolStatus)
	}
	e.expect(e.do("POST", "/role-grants/"+gid+"/end", admin, "application/json", `{"reason":"again"}`), 409, "invalid-transition")
}

func TestMemberCOrgCourseWrites(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	var orgID string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT org_id FROM course WHERE slug = $1`, slug).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	admin := e.user("orgadminx")
	e.onboardMemberC(admin)
	e.grantRole(admin, "org_admin", orgID)
	plain := e.user("plainorg")
	e.onboardMemberC(plain)

	// Patch the Org with If-Match.
	r := e.do("GET", "/orgs/"+orgID, admin, "", "")
	e.expect(r, 200, "")
	etag := r.header.Get("ETag")
	if etag == "" {
		t.Fatalf("org ETag missing: %s", r.raw)
	}
	e.expect(e.do("PATCH", "/orgs/"+orgID, admin, "application/merge-patch+json", `{"name":"Renamed Org"}`),
		428, "precondition-required")
	r = e.do("PATCH", "/orgs/"+orgID, admin, "application/merge-patch+json", `{"name":"Renamed Org"}`, "If-Match", etag)
	e.expect(r, 200, "")
	if r.body["name"] != "Renamed Org" {
		t.Fatalf("patch org: %s", r.raw)
	}
	e.expect(e.do("PATCH", "/orgs/"+orgID, admin, "application/merge-patch+json", `{"kind":"partner"}`, "If-Match", r.header.Get("ETag")),
		422, "validation")
	e.expect(e.do("PATCH", "/orgs/"+orgID, plain, "application/merge-patch+json", `{"name":"Nope"}`, "If-Match", etag),
		403, "forbidden")

	// Create courses: reserved slug refused, valid slug allocated a code.
	e.expect(e.do("POST", "/orgs/"+orgID+"/courses", admin, "application/json",
		`{"slug":"search","title":"X"}`), 422, "validation")
	newSlug := "course-" + e.tag
	r = e.do("POST", "/orgs/"+orgID+"/courses", admin, "application/json",
		fmt.Sprintf(`{"slug":%q,"title":"Brand New Course","summary":"s","meta":{}}`, newSlug))
	e.expect(r, 201, "")
	if len(r.body["code"].(string)) != 3 || r.body["slug"] != newSlug {
		t.Fatalf("created course: %s", r.raw)
	}
	e.expect(e.do("GET", "/courses/"+newSlug, admin, "", ""), 200, "")

	// Patch the course title; slug is read-only.
	r = e.do("GET", "/courses/"+newSlug, admin, "", "")
	cetag := r.header.Get("ETag")
	e.expect(e.do("PATCH", "/courses/"+newSlug, admin, "application/merge-patch+json", `{"slug":"other"}`, "If-Match", cetag),
		422, "validation")
	r = e.do("PATCH", "/courses/"+newSlug, admin, "application/merge-patch+json", `{"title":"Retitled"}`, "If-Match", cetag)
	e.expect(r, 200, "")
	if r.body["title"] != "Retitled" {
		t.Fatalf("patch course: %s", r.raw)
	}

	// Catalogue search.
	r = e.do("POST", "/courses/search", "", "application/json", `{"filter":{"q":"Test Course"}}`)
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, slug) {
		t.Fatalf("search did not find fixture course: %s", r.raw)
	}
	r = e.do("POST", "/courses/search", "", "application/json", `{"filter":{"run_status":{"in":["draft"]}}}`)
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 0 {
		t.Fatalf("draft search should be empty: %s", r.raw)
	}
	e.expect(e.do("POST", "/courses/search", "", "application/json", `{"filter":{"bogus":1}}`), 422, "validation")
}
