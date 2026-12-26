package server

// End-to-end tests over HTTP against a real, migrated PostgreSQL database.
// They are skipped unless TEST_DATABASE_URL is set. Each run makes its own
// Org, Courses, Runs and Users with random codes, so runs do not collide and
// the demo seed is not needed. Use a development database only.
//
//	TEST_DATABASE_URL=postgres://postgres@localhost:5432/commons_dev?sslmode=disable go test ./internal/server/
//
// To test with rbac's row-level policies, apply the rbac migrations too and set
// TEST_APP_DATABASE_URL to a login that is only a member of commons_app.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/content"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/service"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Credentials of the test server.
const (
	forumToken   = "forum-test-token-0123456789abcdef0123"
	contentToken = "content-test-token-0123456789abcdef01"
	searchToken  = "search-test-token-0123456789abcdef012"
)

var testSigner = content.Signer{Secret: []byte("content-test-secret-0123456789abcdef"), BaseURL: "https://content.test"}

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	srv  *httptest.Server
	tag  string // random suffix for names in this run
}

func setup(t *testing.T) *env {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := db.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	// The server may use a login of its own, so that rbac's row-level policies
	// apply to it. The fixtures still use TEST_DATABASE_URL.
	srvPool := pool
	if u := os.Getenv("TEST_APP_DATABASE_URL"); u != "" {
		if srvPool, err = db.Open(context.Background(), u); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srvPool.Close)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(New(Deps{
		Pool: srvPool, Verifier: auth.Multi{Dev: true}, Pager: web.NewPager([]byte("test-secret")), Log: log,
		PublicBaseURL: "https://cdn.test",
		ContentSigner: testSigner,
		Services:      service.Credentials{service.Forum: forumToken, service.Content: contentToken, service.Search: searchToken},
	}))
	t.Cleanup(srv.Close)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return &env{t: t, pool: pool, srv: srv, tag: hex.EncodeToString(b)}
}

type resp struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (e *env) do(method, path, token, ctype, body string, headers ...string) resp {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+"/api/v1"+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	out := resp{status: res.StatusCode, header: res.Header, raw: string(b)}
	_ = json.Unmarshal(b, &out.body)
	return out
}

func (r resp) problem() string {
	t, _ := r.body["type"].(string)
	return strings.TrimPrefix(t, web.ProblemBase)
}

func (e *env) expect(r resp, status int, problem string) {
	e.t.Helper()
	if r.status != status || (problem != "" && r.problem() != problem) {
		e.t.Fatalf("got %d %s, want %d %s\n%s", r.status, r.problem(), status, problem, r.raw)
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// unusedCode finds a free 3-hex code for a new Course.
func (e *env) unusedCode() string {
	for range 50 {
		b := make([]byte, 2)
		_, _ = rand.Read(b)
		c := hex.EncodeToString(b)[:3]
		var taken bool
		_ = e.pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM course WHERE code = $1)`, c).Scan(&taken)
		if !taken {
			return c
		}
	}
	e.t.Fatal("no free course code")
	return ""
}

// fixtures makes one Org, one Course and three Runs: open for enrolment
// with capacity 1, not open yet, and a draft.
func (e *env) fixtures() (courseSlug, open, later, draft string) {
	code := e.unusedCode()
	courseSlug = "test-" + e.tag
	var orgID, courseID string
	ctx := context.Background()
	if err := e.pool.QueryRow(ctx, `INSERT INTO org (name, kind) VALUES ($1, 'hei') RETURNING id`, "Test Org "+e.tag).Scan(&orgID); err != nil {
		e.t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `INSERT INTO course (org_id, code, slug, title) VALUES ($1, $2, $3, $4) RETURNING id`,
		orgID, code, courseSlug, "Test Course "+e.tag).Scan(&courseID); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO run (course_id, org_id, code, name, status, starts_at, ends_at, enrol_opens_at, enrol_closes_at,
	                         capacity, revisions, current_rev) VALUES
	  ($1, $2, '001', 'Open', 'enrolling', now() + interval '5 days', now() + interval '50 days',
	   now() - interval '1 day', now() + interval '10 days', 1, $3, 1),
	  ($1, $2, '002', 'Later', 'scheduled', now() + interval '40 days', now() + interval '90 days',
	   now() + interval '10 days', now() + interval '45 days', NULL, $4, 1),
	  ($1, $2, '003', 'Draft', 'draft', NULL, NULL, NULL, NULL, NULL, '[]', NULL)`,
		courseID, orgID,
		fmt.Sprintf(`[{"rev_no": 1, "item_ids": ["%[1]s-001-01", "%[1]s-001-02"]}]`, code),
		fmt.Sprintf(`[{"rev_no": 1, "item_ids": ["%s-002-01"]}]`, code))
	return courseSlug, code + "-001", code + "-002", code + "-003"
}

func (e *env) user(name string) string { return "dev:" + name + "_" + e.tag }

const onboardingBody = `{"date_of_birth": "2001-02-03", "consents": []}`

func TestFlowOnboardEnrolWithdraw(t *testing.T) {
	e := setup(t)
	// No consent notices are required in a bare test database, unless the
	// seed set them. Use them if present.
	body := onboardingBody
	var notices []map[string]any
	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT value FROM platform_setting WHERE key = 'consent_notices'`).Scan(&raw); err == nil {
		_ = json.Unmarshal(raw, &notices)
		var cs []string
		for _, n := range notices {
			if n["required"] == true {
				cs = append(cs, fmt.Sprintf(`{"purpose": %q, "action": "grant", "notice_version": %q, "notice_sha256": %q}`,
					n["purpose"], n["notice_version"], n["notice_sha256"]))
			}
		}
		body = `{"date_of_birth": "2001-02-03", "consents": [` + strings.Join(cs, ",") + `]}`
	}

	slug, open, later, draft := e.fixtures()
	asha, ravi := e.user("asha"), e.user("ravi")

	// First sign-in makes the User with the platform run_auditor grant.
	r := e.do("GET", "/users/me", asha, "", "")
	e.expect(r, 200, "")
	if r.body["onboarding"].(map[string]any)["finished"] != false || r.header.Get("ETag") == "" {
		t.Fatalf("new user: %s", r.raw)
	}
	grants := r.body["grants"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["role"] != "run_auditor" {
		t.Fatalf("grants: %v", grants)
	}
	if !strings.HasSuffix(r.body["created_at"].(string), "+05:30") {
		t.Fatalf("created_at not in IST: %v", r.body["created_at"])
	}

	// The on-boarding gate.
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", asha, "", ""), 403, "onboarding-required")
	e.expect(e.do("POST", "/users/me/onboarding", asha, "application/json", `{"date_of_birth": "2001-02-30"}`), 422, "validation")
	e.expect(e.do("POST", "/users/me/onboarding", asha, "text/plain", body), 415, "unsupported-media-type")
	r = e.do("POST", "/users/me/onboarding", asha, "application/json", body)
	e.expect(r, 200, "")
	if r.body["legal_name"] == nil || r.body["is_minor"] != false {
		t.Fatalf("onboarded: %s", r.raw)
	}
	e.expect(e.do("POST", "/users/me/onboarding", ravi, "application/json", body), 200, "")

	// Catalogue: the Course is listed, the draft Run is hidden.
	r = e.do("GET", "/courses/"+slug, "", "", "")
	e.expect(r, 200, "")
	if n := len(r.body["current_runs"].([]any)); n != 2 {
		t.Fatalf("current_runs = %d, want 2", n)
	}
	e.expect(e.do("GET", "/runs/"+draft, "", "", ""), 404, "not-found")
	e.expect(e.do("GET", "/runs/"+draft, asha, "", ""), 404, "not-found")

	// Enrol, and the refusals of flow 4.
	r = e.do("POST", "/runs/"+open+"/enrolments", asha, "", "")
	e.expect(r, 201, "")
	enrolment := r.body["id"].(string)
	if r.header.Get("Location") != "/api/v1/enrolments/"+enrolment {
		t.Fatalf("Location = %q", r.header.Get("Location"))
	}
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", asha, "", ""), 409, "already-enrolled")
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", ravi, "", ""), 409, "run-full")
	e.expect(e.do("POST", "/runs/"+later+"/enrolments", asha, "", ""), 409, "enrolment-closed")
	e.expect(e.do("POST", "/runs/"+draft+"/enrolments", asha, "", ""), 404, "not-found")

	// The learner grant exists while enrolled.
	r = e.do("GET", "/users/me", asha, "", "")
	if !strings.Contains(r.raw, `"role":"learner"`) {
		t.Fatalf("no learner grant: %s", r.raw)
	}

	// Someone else's Enrolment is hidden.
	e.expect(e.do("GET", "/enrolments/"+enrolment, ravi, "", ""), 404, "not-found")
	e.expect(e.do("GET", "/enrolments/"+enrolment, asha, "", ""), 200, "")

	// Withdraw frees the seat and ends the grant.
	r = e.do("POST", "/enrolments/"+enrolment+"/withdraw", asha, "", "")
	e.expect(r, 200, "")
	if r.body["status"] != "withdrawn" {
		t.Fatalf("status = %v", r.body["status"])
	}
	e.expect(e.do("POST", "/enrolments/"+enrolment+"/withdraw", asha, "", ""), 409, "invalid-transition")
	if strings.Contains(e.do("GET", "/users/me", asha, "", "").raw, `"role":"learner"`) {
		t.Fatal("learner grant still active after withdrawal")
	}
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", ravi, "", ""), 201, "")

	// Re-enrolling reactivates the same row: 200, not 201. The seat is
	// ravi's now, so free it first.
	e.exec(`UPDATE run SET capacity = NULL WHERE id = (SELECT id FROM run WHERE name = 'Open' AND course_id = (SELECT id FROM course WHERE slug = $1))`, slug)
	r = e.do("POST", "/runs/"+open+"/enrolments", asha, "", "")
	e.expect(r, 200, "")
	if r.body["id"] != enrolment {
		t.Fatalf("reactivation made a new row: %v", r.body["id"])
	}

	// My enrolments.
	r = e.do("GET", "/users/me/enrolments?limit=1", asha, "", "")
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 1 {
		t.Fatalf("items: %s", r.raw)
	}

	// Each write left an AuditEvent with the request id.
	var n int
	if err := e.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM audit_event
		 WHERE object_id = $1 AND action IN ('enrolment.create', 'enrolment.withdraw', 'enrolment.reactivate')
		   AND request_id IS NOT NULL`, enrolment).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("enrolment audit events = %d, want 3", n)
	}
}

func TestPatchMe(t *testing.T) {
	e := setup(t)
	u := e.user("pat")
	r := e.do("GET", "/users/me", u, "", "")
	e.expect(r, 200, "")
	tag := r.header.Get("ETag")
	const mp = "application/merge-patch+json"

	e.expect(e.do("PATCH", "/users/me", u, mp, `{"display_name": "Pat"}`), 428, "precondition-required")
	e.expect(e.do("PATCH", "/users/me", u, mp, `{"display_name": "Pat"}`, "If-Match", `"old"`), 412, "precondition-failed")
	e.expect(e.do("PATCH", "/users/me", u, "application/json", `{"display_name": "Pat"}`, "If-Match", tag), 415, "unsupported-media-type")
	e.expect(e.do("PATCH", "/users/me", u, mp, `{"display_name": "123"}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PATCH", "/users/me", u, mp, `{"display_name": null}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PATCH", "/users/me", u, mp, `{"status": "active"}`, "If-Match", tag), 422, "validation")

	r = e.do("PATCH", "/users/me", u, mp, `{"display_name": "Pat Two", "meta": {"a": {"b": 1}, "c": 2}}`, "If-Match", tag)
	e.expect(r, 200, "")
	if r.body["display_name"] != "Pat Two" || r.header.Get("ETag") == tag {
		t.Fatalf("patched: %s", r.raw)
	}
	// Merge patch: null removes a key, objects merge.
	r = e.do("PATCH", "/users/me", u, mp, `{"meta": {"a": {"d": 3}, "c": null}}`, "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	meta := r.body["meta"].(map[string]any)
	if _, ok := meta["c"]; ok || meta["a"].(map[string]any)["b"] != float64(1) || meta["a"].(map[string]any)["d"] != float64(3) {
		t.Fatalf("meta = %v", meta)
	}
}

func TestUserStatusRules(t *testing.T) {
	e := setup(t)
	sus, gone := e.user("sus"), e.user("gone")
	e.expect(e.do("GET", "/users/me", sus, "", ""), 200, "")
	e.expect(e.do("GET", "/users/me", gone, "", ""), 200, "")
	e.exec(`UPDATE app_user SET status = 'suspended' WHERE oidc_subject = $1`, strings.Replace(sus, "dev:", "dev|", 1))
	e.exec(`UPDATE app_user SET status = 'erased', email = NULL, display_name = 'erased user' WHERE oidc_subject = $1`,
		strings.Replace(gone, "dev:", "dev|", 1))

	e.expect(e.do("GET", "/users/me", sus, "", ""), 200, "")
	e.expect(e.do("GET", "/users/me/enrolments", sus, "", ""), 403, "user-suspended")
	e.expect(e.do("GET", "/users/me", gone, "", ""), 410, "user-erased")
	e.expect(e.do("GET", "/courses", gone, "", ""), 410, "user-erased")
}

func TestTokensAndPublicReads(t *testing.T) {
	e := setup(t)
	r := e.do("GET", "/users/me", "", "", "")
	e.expect(r, 401, "unauthenticated")
	if r.header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q", r.header.Get("WWW-Authenticate"))
	}
	r = e.do("GET", "/courses", "not-a-token", "", "")
	e.expect(r, 401, "unauthenticated")
	if !strings.Contains(r.header.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("WWW-Authenticate = %q", r.header.Get("WWW-Authenticate"))
	}
	e.expect(e.do("GET", "/courses", "", "", ""), 200, "")
	e.expect(e.do("GET", "/courses?limit=101", "", "", ""), 422, "validation")
	e.expect(e.do("GET", "/courses?cursor=forged.cursor", "", "", ""), 422, "validation")
	e.expect(e.do("GET", "/no/such/thing", "", "", ""), 404, "not-found")
	e.expect(e.do("GET", "/runs/not-a-run", "", "", ""), 404, "not-found")
}

func TestProgressAndCompletion(t *testing.T) {
	e := setup(t)
	_, run, _, _ := e.fixtures()
	// This test records progress, so make the fixture Run available now rather
	// than at the default starts_at five days in the future.
	e.exec(`UPDATE run ru SET starts_at = now() - interval '1 hour'
		FROM course c WHERE c.id = ru.course_id AND c.code || '-' || ru.code = $1`, run)
	user := e.user("learner")
	e.expect(e.do("GET", "/users/me", user, "", ""), 200, "")
	body := onboardingBody
	var notices []map[string]any
	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT value FROM platform_setting WHERE key = 'consent_notices'`).Scan(&raw); err == nil {
		_ = json.Unmarshal(raw, &notices)
		var cs []string
		for _, n := range notices {
			if n["required"] == true {
				cs = append(cs, fmt.Sprintf(`{"purpose":%q,"action":"grant","notice_version":%q,"notice_sha256":%q}`, n["purpose"], n["notice_version"], n["notice_sha256"]))
			}
		}
		body = `{"date_of_birth":"2001-02-03","consents":[` + strings.Join(cs, ",") + `]}`
	}
	e.expect(e.do("POST", "/users/me/onboarding", user, "application/json", body), 200, "")
	r := e.do("POST", "/runs/"+run+"/enrolments", user, "", "")
	e.expect(r, 201, "")
	eid := r.body["id"].(string)
	// The fixture Run starts in 5 days; items open from its start (flow 3).
	e.exec(`UPDATE run SET starts_at = now() - interval '1 hour'
		WHERE id = (SELECT run_id FROM enrolment WHERE id = $1)`, eid)
	item := run + "-01"
	path := "/enrolments/" + eid + "/progress/" + item
	e.expect(e.do("PUT", path, user, "application/json", `{"state":"in_progress","last_position":17}`), 200, "")
	r = e.do("GET", "/enrolments/"+eid+"/progress", user, "", "")
	e.expect(r, 200, "")
	items := r.body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["state"] != "in_progress" {
		t.Fatalf("progress list: %s", r.raw)
	}
	// Backward state changes leave the current state intact.
	r = e.do("PUT", path, user, "application/json", `{"state":"not_started","last_position":2}`)
	e.expect(r, 200, "")
	if r.body["state"] != "in_progress" {
		t.Fatalf("progress moved backwards: %s", r.raw)
	}
	// Explicit completion may leave unfinished items as they are.
	r = e.do("POST", "/enrolments/"+eid+"/complete", user, "application/json", `{"mark_items_done":false}`)
	e.expect(r, 200, "")
	if r.body["status"] != "completed" {
		t.Fatalf("completion: %s", r.raw)
	}
	e.expect(e.do("POST", "/enrolments/"+eid+"/complete", user, "application/json", `{}`), 409, "invalid-transition")
	r = e.do("GET", "/users/me/completed-courses?limit=5", user, "", "")
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 1 {
		t.Fatalf("completed courses: %s", r.raw)
	}
}
