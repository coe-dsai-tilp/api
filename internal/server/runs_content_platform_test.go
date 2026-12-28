package server

// Tests for the Run lifecycle, content reads, platform settings and audit,
// and the internal API. Same rules as integration_test.go: they need
// TEST_DATABASE_URL and make their own data.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// onboard finishes on-boarding for a dev token, accepting the required
// consent notices if the database has any.
func (e *env) onboard(token string) string {
	e.t.Helper()
	body := onboardingBody
	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT value FROM platform_setting WHERE key = 'consent_notices'`).Scan(&raw); err == nil {
		var notices []map[string]any
		_ = json.Unmarshal(raw, &notices)
		var cs []string
		for _, n := range notices {
			if n["required"] == true {
				cs = append(cs, fmt.Sprintf(`{"purpose": %q, "action": "grant", "notice_version": %q, "notice_sha256": %q}`,
					n["purpose"], n["notice_version"], n["notice_sha256"]))
			}
		}
		body = `{"date_of_birth": "1990-02-03", "consents": [` + strings.Join(cs, ",") + `]}`
	}
	e.expect(e.do("POST", "/users/me/onboarding", token, "application/json", body), 200, "")
	return e.userID(token)
}

// userID finds the User of a dev token, making them on first use.
func (e *env) userID(token string) string {
	e.t.Helper()
	e.expect(e.do("GET", "/users/me", token, "", ""), 200, "")
	var id string
	sub := strings.Replace(token, "dev:", "dev|", 1)
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM app_user WHERE oidc_subject = $1`, sub).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// grant gives a role at a scope. scopeID is "" for the platform.
func (e *env) grant(userID, role, scopeType, scopeID string) {
	e.t.Helper()
	var sid any
	if scopeID != "" {
		sid = scopeID
	}
	e.exec(`INSERT INTO role_grant (user_id, role_id, scope_type, scope_id)
	        SELECT $1, id, $3, $4 FROM role WHERE name = $2`, userID, role, scopeType, sid)
}

func (e *env) scalar(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (e *env) courseIDs(slug string) (courseID, orgID string) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT id, org_id FROM course WHERE slug = $1`, slug).Scan(&courseID, &orgID); err != nil {
		e.t.Fatal(err)
	}
	return
}

const mergePatch = "application/merge-patch+json"

func ts(d time.Duration) string { return time.Now().Add(d).Format(time.RFC3339) }

func TestRunLifecycle(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	author, moderator, admin, stranger := e.user("author"), e.user("mod"), e.user("admin"), e.user("stranger")
	authorID := e.onboard(author)
	e.grant(authorID, "author", "course", courseID)
	e.grant(e.onboard(moderator), "course_moderator", "course", courseID)
	e.grant(e.onboard(admin), "org_admin", "org", orgID)
	e.onboard(stranger)
	other := e.user("otherauthor")
	e.grant(e.onboard(other), "author", "course", courseID)

	// Create.
	e.expect(e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{}`), 422, "validation")
	e.expect(e.do("POST", "/courses/"+slug+"/runs", stranger, "application/json", `{"name": "X"}`), 403, "forbidden")
	e.expect(e.do("POST", "/courses/no-such-course-"+e.tag+"/runs", author, "application/json", `{"name": "X"}`), 404, "not-found")
	e.expect(e.do("POST", "/courses/"+slug+"/runs", author, "application/json",
		`{"name": "X", "meta": {"date_history": []}}`), 422, "validation")
	e.expect(e.do("POST", "/courses/"+slug+"/runs", author, "application/json",
		`{"name": "X", "access_mode": "open"}`), 422, "validation")
	r := e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Jan batch", "meta": {"language": "en-IN"}}`)
	e.expect(r, 201, "")
	run, runUUID := r.body["short"].(string), r.body["id"].(string)
	if r.body["status"] != "draft" || r.body["current_rev"] != nil || r.header.Get("Location") != "/api/v1/runs/"+run {
		t.Fatalf("created: %s %v", r.raw, r.header)
	}
	job := r.body["job"].(map[string]any)
	if e.scalar(`SELECT kind FROM job WHERE id = $1`, job["id"]) != "repo.create" {
		t.Fatal("no repo.create job")
	}
	if e.scalar(`SELECT count(*)::text FROM role_grant g JOIN role ro ON ro.id = g.role_id
	              WHERE g.user_id = $1 AND g.scope_id = $2 AND ro.name IN ('author', 'course_moderator')`,
		authorID, r.body["id"]) != "2" {
		t.Fatal("creator grants missing")
	}

	// Hidden from the public, listed for staff.
	e.expect(e.do("GET", "/runs/"+run, "", "", ""), 404, "not-found")
	r = e.do("GET", "/runs?course="+slug, author, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, `"short":"`+run+`"`) {
		t.Fatalf("GET /runs misses the new run: %s", r.raw)
	}
	r = e.do("GET", "/runs?status=draft&limit=1", stranger, "", "")
	e.expect(r, 200, "")
	if strings.Contains(r.raw, run) {
		t.Fatal("stranger lists the draft")
	}
	e.expect(e.do("GET", "/runs?status=nope", author, "", ""), 422, "validation")

	// PATCH: If-Match, validation, dates and access.
	r = e.do("GET", "/runs/"+run, author, "", "")
	tag := r.header.Get("ETag")
	patch := fmt.Sprintf(`{"enrol_opens_at": %q, "enrol_closes_at": %q, "starts_at": %q, "ends_at": %q}`,
		ts(-24*time.Hour), ts(10*24*time.Hour), ts(5*24*time.Hour), ts(50*24*time.Hour))
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, patch), 428, "precondition-required")
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, patch, "If-Match", `"stale"`), 412, "precondition-failed")
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, `{"status": "running"}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, `{"access_mode": "open"}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, `{"starts_at": "2027-01-01T09:00:00"}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PATCH", "/runs/"+run, stranger, mergePatch, patch, "If-Match", tag), 404, "not-found")
	r = e.do("PATCH", "/runs/"+run, author, mergePatch, patch, "If-Match", tag)
	e.expect(r, 200, "")
	if r.body["job"] != nil || r.header.Get("ETag") == tag {
		t.Fatalf("date patch: %s", r.raw)
	}
	if h := r.body["meta"].(map[string]any)["date_history"].([]any); len(h) != 4 {
		t.Fatalf("date_history = %v", h)
	}
	r = e.do("PATCH", "/runs/"+run, author, mergePatch, `{"access_mode": "preview", "access_audience": "all"}`, "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	if r.body["job"] == nil || r.body["access_mode"] != "preview" {
		t.Fatalf("access patch: %s", r.raw)
	}

	// Submit, then approve: needs a revision.
	// The creator holds course_moderator on the Run, so may approve; another
	// author of the Course may not.
	e.expect(e.do("POST", "/runs/"+run+"/approve", other, "", ""), 403, "forbidden")
	r = e.do("POST", "/runs/"+run+"/submit", author, "", "")
	e.expect(r, 200, "")
	if r.body["status"] != "submitted" {
		t.Fatalf("submit: %s", r.raw)
	}
	e.expect(e.do("POST", "/runs/"+run+"/submit", author, "", ""), 409, "invalid-transition")
	r = e.do("POST", "/runs/"+run+"/approve", moderator, "", "")
	e.expect(r, 409, "invalid-transition")
	if !strings.Contains(r.raw, `"missing":["current_rev"]`) {
		t.Fatalf("missing: %s", r.raw)
	}
	e.exec(`UPDATE run SET revisions = '[{"rev_no": 1, "item_ids": []}]', current_rev = 1 WHERE id = $1`, runUUID)
	r = e.do("POST", "/runs/"+run+"/approve", moderator, "", "")
	e.expect(r, 200, "")
	if r.body["status"] != "enrolling" || r.body["approved_by"] == nil {
		t.Fatalf("late approval goes to enrolling: %s", r.raw)
	}
	e.expect(e.do("GET", "/runs/"+run, "", "", ""), 200, "")

	// A date change moves the status, here forward to running.
	r = e.do("GET", "/runs/"+run, author, "", "")
	r = e.do("PATCH", "/runs/"+run, author, mergePatch, fmt.Sprintf(`{"starts_at": %q}`, ts(-time.Hour)), "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	if r.body["status"] != "running" {
		t.Fatalf("date move: %s", r.raw)
	}
	e.expect(e.do("PATCH", "/runs/"+run, author, mergePatch, `{"starts_at": null}`, "If-Match", r.header.Get("ETag")), 422, "validation")

	// Suspend and restore (flow 5).
	e.expect(e.do("POST", "/runs/"+run+"/suspend", author, "application/json", `{"reason": "x"}`), 403, "forbidden")
	e.expect(e.do("POST", "/runs/"+run+"/suspend", admin, "application/json", `{"reason": ""}`), 422, "validation")
	r = e.do("POST", "/runs/"+run+"/suspend", admin, "application/json", `{"reason": "Licence not cleared"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "suspended" || r.body["job"] == nil {
		t.Fatalf("suspend: %s", r.raw)
	}
	e.expect(e.do("GET", "/runs/"+run, "", "", ""), 404, "not-found")
	e.expect(e.do("POST", "/runs/"+run+"/suspend", admin, "application/json", `{"reason": "again"}`), 409, "invalid-transition")
	r = e.do("POST", "/runs/"+run+"/restore", admin, "application/json", `{"reason": "Cleared"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "running" || r.body["job"] == nil {
		t.Fatalf("restore: %s", r.raw)
	}
	if _, kept := r.body["meta"].(map[string]any)["suspended_from"]; kept {
		t.Fatal("suspended_from left in meta")
	}

	// Dates that change while it is suspended count when it is restored, also backward.
	e.expect(e.do("POST", "/runs/"+run+"/suspend", admin, "application/json", `{"reason": "Moved"}`), 200, "")
	r = e.do("GET", "/runs/"+run, author, "", "")
	r = e.do("PATCH", "/runs/"+run, author, mergePatch, fmt.Sprintf(`{"enrol_opens_at": %q, "starts_at": %q}`,
		ts(7*24*time.Hour), ts(14*24*time.Hour)), "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	if r.body["status"] != "suspended" {
		t.Fatalf("date change while suspended: %s", r.raw)
	}
	r = e.do("POST", "/runs/"+run+"/restore", admin, "application/json", `{"reason": "New dates"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "scheduled" {
		t.Fatalf("restore with later dates: %s", r.raw)
	}
	r = e.do("GET", "/runs/"+run, author, "", "")
	r = e.do("PATCH", "/runs/"+run, author, mergePatch, fmt.Sprintf(`{"enrol_opens_at": %q, "starts_at": %q}`,
		ts(-24*time.Hour), ts(-time.Hour)), "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	if r.body["status"] != "running" {
		t.Fatalf("dates back: %s", r.raw)
	}

	// Close by dates, then archive.
	e.expect(e.do("POST", "/runs/"+run+"/archive", author, "", ""), 409, "invalid-transition")
	r = e.do("GET", "/runs/"+run, author, "", "")
	r = e.do("PATCH", "/runs/"+run, author, mergePatch,
		fmt.Sprintf(`{"starts_at": %q, "ends_at": %q}`, ts(-48*time.Hour), ts(-24*time.Hour)), "If-Match", r.header.Get("ETag"))
	e.expect(r, 200, "")
	if r.body["status"] != "closed" {
		t.Fatalf("close by dates: %s", r.raw)
	}
	r = e.do("POST", "/runs/"+run+"/archive", author, "", "")
	e.expect(r, 200, "")
	if r.body["status"] != "archived" {
		t.Fatalf("archive: %s", r.raw)
	}

	// Reject sends a second Run back to draft and tells its authors.
	r = e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Second"}`)
	e.expect(r, 201, "")
	second := r.body["short"].(string)
	e.expect(e.do("POST", "/runs/"+second+"/reject", moderator, "application/json", `{"reason": "no"}`), 409, "invalid-transition")
	e.expect(e.do("POST", "/runs/"+second+"/submit", author, "", ""), 200, "")
	r = e.do("POST", "/runs/"+second+"/reject", moderator, "application/json", `{"reason": "Week 3 licence"}`)
	e.expect(r, 200, "")
	if r.body["status"] != "draft" {
		t.Fatalf("reject: %s", r.raw)
	}
	if e.scalar(`SELECT count(*)::text FROM notice WHERE user_id = $1 AND kind = 'run' AND text LIKE '%Week 3 licence%'`, authorID) != "1" {
		t.Fatal("no rejection notice for the author")
	}

	// Idempotency-Key: a retry replays, a different body is refused.
	key := "8f14e45f-ceea-467a-9575-" + e.tag + "aabb"
	r1 := e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Retry"}`, "Idempotency-Key", key)
	e.expect(r1, 201, "")
	r2 := e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Retry"}`, "Idempotency-Key", key)
	e.expect(r2, 201, "")
	if r1.body["id"] != r2.body["id"] || r2.header.Get("Location") != r1.header.Get("Location") {
		t.Fatalf("replay made a new run: %v vs %v", r1.body["id"], r2.body["id"])
	}
	e.expect(e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Other"}`, "Idempotency-Key", key), 422, "idempotency-key-reuse")
	e.expect(e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Other"}`, "Idempotency-Key", "nope"), 400, "malformed-request")

	// The state actions were audited.
	if n := e.scalar(`SELECT count(DISTINCT action)::text FROM audit_event WHERE object_id = $1
	                    AND action IN ('run.create', 'run.update', 'run.submit', 'run.approve', 'run.move', 'run.suspend', 'run.restore', 'run.archive')`, runUUID); n != "8" {
		t.Fatalf("audit actions = %s, want 8", n)
	}
}

func TestContentReads(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	code := strings.Split(open, "-")[0]
	id := func(n string) string { return code + "-004-" + n }
	rev := fmt.Sprintf(`[{"rev_no": 1, "s3_prefix": "runs/x/1/",
	  "item_ids": ["%[1]s", "%[2]s", "%[3]s", "%[4]s"],
	  "schedule": {"%[3]s": {"starts_at": %[5]q, "ends_at": null}},
	  "manifest": {"items": [
	    {"item_id": "%[1]s", "title": "Welcome", "kind": "page", "path": "intro/", "flags": {"teaser": true}},
	    {"item_id": "%[2]s", "title": "Sample", "kind": "video", "path": "w1/sample/", "flags": {"preview": true}},
	    {"item_id": "%[3]s", "title": "Lecture", "kind": "video", "path": "w1/lecture/", "flags": {}},
	    {"item_id": "%[4]s", "title": "Old", "kind": "page", "path": "old/", "flags": {"hidden": true}}]}}]`,
		id("01"), id("02"), id("03"), id("04"), ts(24*time.Hour))
	e.exec(`INSERT INTO run (course_id, org_id, code, name, status, starts_at, ends_at, enrol_opens_at, enrol_closes_at,
	                         access_mode, access_audience, revisions, current_rev)
	        SELECT $1, org_id, '004', 'Content', 'enrolling', now() + interval '5 days', now() + interval '50 days',
	               now() - interval '1 day', now() + interval '10 days', 'preview', 'all', $2, 1
	          FROM course WHERE id = $1`, courseID, rev)
	open = code + "-004"

	// Anonymous: teaser and preview are public, the lecture needs an
	// enrolment, the hidden item is not listed.
	r := e.do("GET", "/runs/"+open+"/items", "", "", "")
	e.expect(r, 200, "")
	items := r.body["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("outline: %s", r.raw)
	}
	read := func(i int) map[string]any { return items[i].(map[string]any)["read"].(map[string]any) }
	if read(0)["via"] != "public" || !strings.HasPrefix(read(0)["href"].(string), "https://cdn.test/public/runs/") ||
		read(1)["via"] != "public" || read(2)["via"] != "none" || read(2)["reason"] != "enrolment-required" {
		t.Fatalf("outline reads: %s", r.raw)
	}
	e.expect(e.do("GET", "/runs/"+open+"/items/"+id("03"), "", "", ""), 401, "unauthenticated")
	e.expect(e.do("GET", "/runs/"+open+"/items/"+id("04"), "", "", ""), 404, "not-found")
	e.expect(e.do("GET", "/runs/"+open+"/items/"+code+"-004-ff", "", "", ""), 404, "not-found")
	r = e.do("GET", "/runs/"+open+"/items/"+id("01"), "", "", "")
	e.expect(r, 200, "")
	if r.body["read"].(map[string]any)["via"] != "public" {
		t.Fatalf("teaser read: %s", r.raw)
	}

	// An enrolled learner waits for the schedule, then reads gated.
	learner := e.user("learner")
	learnerID := e.onboard(learner)
	e.expect(e.do("GET", "/runs/"+open+"/items/"+id("03"), learner, "", ""), 403, "enrolment-required")
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", learner, "", ""), 201, "")
	r = e.do("GET", "/runs/"+open+"/items/"+id("03"), learner, "", "")
	e.expect(r, 403, "not-yet-available")
	if r.body["available_from"] == nil {
		t.Fatalf("no available_from: %s", r.raw)
	}
	// Revisions are append-only: a schedule-only revision 2 drops the
	// lecture's own start, so it starts with the Run, which has started.
	e.exec(`UPDATE run SET revisions = revisions || jsonb_build_array(
	          jsonb_set(jsonb_set(revisions -> 0, '{rev_no}', '2'), '{s3_prefix}', '"runs/x/2/"') - 'schedule'),
	          current_rev = 2, starts_at = now() - interval '1 hour', ends_at = now() + interval '9 days'
	         WHERE course_id = $1 AND code = '004'`, courseID)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/runs/"+open+"/items/"+id("03"), nil)
	req.Header.Set("Authorization", "Bearer "+learner)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	loc := res.Header.Get("Location")
	if res.StatusCode != 302 || !strings.HasPrefix(loc, "https://content.test/g/start?t=") {
		t.Fatalf("gated read: %d %q", res.StatusCode, loc)
	}
	u, _ := url.Parse(loc)
	st, err := testSigner.Verify(u.Query().Get("t"), time.Now())
	if err != nil || st.User != learnerID || st.ItemID != id("03") || st.RevNo != 2 {
		t.Fatalf("start token: %v %+v", err, st)
	}
	r = e.do("GET", "/runs/"+open+"/items/"+id("03"), learner, "", "", "Accept", "application/json")
	e.expect(r, 200, "")
	if rd := r.body["read"].(map[string]any); rd["via"] != "gated" || rd["expires_at"] == nil {
		t.Fatalf("gated JSON: %s", r.raw)
	}

	// Files inside an item.
	e.expect(e.do("GET", "/runs/"+open+"/items/"+id("03")+"/files?path=../../x", learner, "", ""), 404, "not-found")
	e.expect(e.do("GET", "/runs/"+open+"/items/"+id("03")+"/files", learner, "", ""), 404, "not-found")
	r = e.do("GET", "/runs/"+open+"/items/"+id("03")+"/files?path=fig1.png", learner, "", "", "Accept", "application/json")
	e.expect(r, 200, "")
	if !strings.HasPrefix(r.body["url"].(string), "https://content.test/g/start?t=") {
		t.Fatalf("file: %s", r.raw)
	}

	// Staff see hidden items, flagged.
	staff := e.user("staff")
	e.grant(e.onboard(staff), "author", "course", courseID)
	r = e.do("GET", "/runs/"+open+"/items", staff, "", "")
	if len(r.body["items"].([]any)) != 4 || !strings.Contains(r.raw, `"hidden":true`) {
		t.Fatalf("staff outline: %s", r.raw)
	}

	// The content host's auth subrequest.
	runID := e.scalar(`SELECT id FROM run WHERE course_id = $1 AND code = '004'`, courseID)
	gated := func(token, user, path string) resp {
		return e.doInternal("GET", "/internal/gated-auth?run="+runID+"&rev=2&path="+url.QueryEscape(path), token, "", "", "X-Commons-User", user)
	}
	r = gated(contentToken, learnerID, "w1/lecture/index.html")
	e.expect(r, 200, "")
	if r.header.Get("X-Commons-S3-Key") != "runs/x/2/w1/lecture/index.html" {
		t.Fatalf("S3 key = %q", r.header.Get("X-Commons-S3-Key"))
	}
	e.expect(gated(contentToken, learnerID, "old/index.html"), 404, "not-found")
	e.expect(gated(contentToken, e.userID(e.user("nobody")), "w1/lecture/index.html"), 403, "enrolment-required")
	e.expect(gated(forumToken, learnerID, "w1/lecture/index.html"), 403, "forbidden")
	e.expect(gated("", learnerID, "w1/lecture/index.html"), 401, "unauthenticated")
}

// doInternal calls a path outside /api/v1.
func (e *env) doInternal(method, path, token, ctype, body string, headers ...string) resp {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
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
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	out := resp{status: res.StatusCode, header: res.Header, raw: b.String()}
	_ = json.Unmarshal([]byte(out.raw), &out.body)
	return out
}

func TestSettingsAndAudit(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	_, orgID := e.courseIDs(slug)
	admin, auditor, plain := e.user("padmin"), e.user("auditor"), e.user("plain")
	adminID := e.onboard(admin)
	e.grant(adminID, "platform_admin", "platform", "")
	e.grant(adminID, "log_auditor", "platform", "") // platform_admin has no audit.read
	e.grant(e.onboard(auditor), "log_auditor", "org", orgID)
	e.onboard(plain)

	// Settings.
	e.expect(e.do("GET", "/settings", plain, "", ""), 403, "forbidden")
	r := e.do("GET", "/settings", admin, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, `"key":"upload_expiry"`) {
		t.Fatalf("settings: %s", r.raw)
	}
	e.expect(e.do("GET", "/settings/no_such_key", admin, "", ""), 404, "not-found")
	r = e.do("GET", "/settings/upload_expiry", admin, "", "")
	e.expect(r, 200, "")
	old, _ := json.Marshal(r.body["value"])
	tag := r.header.Get("ETag")
	e.expect(e.do("PUT", "/settings/upload_expiry", admin, "application/json", `{"value": "P2D"}`), 428, "precondition-required")
	e.expect(e.do("PUT", "/settings/upload_expiry", admin, "application/json", `{"value": "two days"}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PUT", "/settings/upload_part_size", admin, "application/json", `{"value": 1024}`, "If-Match", tag), 422, "validation")
	e.expect(e.do("PUT", "/settings/no_such_key", admin, "application/json", `{"value": 1}`, "If-Match", tag), 404, "not-found")
	e.expect(e.do("PUT", "/settings/upload_expiry", plain, "application/json", `{"value": "P2D"}`, "If-Match", tag), 403, "forbidden")
	r = e.do("PUT", "/settings/upload_expiry", admin, "application/json", `{"value": "P2D"}`, "If-Match", tag)
	e.expect(r, 200, "")
	if r.body["value"] != "P2D" || r.body["updated_by"] == nil {
		t.Fatalf("put: %s", r.raw)
	}
	e.expect(e.do("PUT", "/settings/upload_expiry", admin, "application/json", `{"value": `+string(old)+`}`, "If-Match", r.header.Get("ETag")), 200, "")

	// A write in the test Org, then audit reads.
	learner := e.user("alearner")
	e.onboard(learner)
	e.expect(e.do("POST", "/runs/"+open+"/enrolments", learner, "", ""), 201, "")

	e.expect(e.do("POST", "/audit-events/search", plain, "application/json", `{}`), 403, "forbidden")
	e.expect(e.do("POST", "/audit-events/search", auditor, "application/json", `{"filter": {"colour": "red"}}`), 422, "validation")
	e.expect(e.do("POST", "/audit-events/search", auditor, "application/json", `{"sort": ["occurred_at"]}`), 422, "validation")
	r = e.do("POST", "/audit-events/search", auditor, "application/json", `{"filter": {"action": {"in": ["enrolment.create", "setting.update"]}}}`)
	e.expect(r, 200, "")
	// The Org auditor sees the enrolment in its Org, not the platform setting change.
	if !strings.Contains(r.raw, `"action":"enrolment.create"`) || strings.Contains(r.raw, `"action":"setting.update"`) {
		t.Fatalf("scoped audit: %s", r.raw)
	}
	for _, it := range r.body["items"].([]any) {
		if org, _ := it.(map[string]any)["org"].(map[string]any); org == nil || org["id"] != orgID {
			t.Fatalf("event outside the Org: %v", it)
		}
	}
	r = e.do("POST", "/audit-events/search", admin, "application/json", `{"filter": {"action": "setting.update"}, "limit": 1}`)
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) != 1 || r.body["next_cursor"] == nil {
		t.Fatalf("platform audit page: %s", r.raw)
	}
	next := r.body["next_cursor"].(string)
	r = e.do("POST", "/audit-events/search", admin, "application/json", `{"filter": {"action": "setting.update"}, "limit": 1, "cursor": "`+next+`"}`)
	e.expect(r, 200, "")
	e.expect(e.do("POST", "/audit-events/search", admin, "application/json", `{"filter": {"action": "run.create"}, "limit": 1, "cursor": "`+next+`"}`), 422, "validation")

	r = e.do("GET", "/audit-events?action=enrolment.create&from="+url.QueryEscape(ts(-time.Hour)), auditor, "", "")
	e.expect(r, 200, "")
	if len(r.body["items"].([]any)) == 0 {
		t.Fatalf("bot list: %s", r.raw)
	}
	e.expect(e.do("GET", "/audit-events?from=yesterday", auditor, "", ""), 422, "validation")
	if e.scalar(`SELECT count(*)::text FROM audit_event WHERE action = 'audit.search' AND actor_user_id = $1`, e.userID(auditor)) == "0" {
		t.Fatal("audit searches are not audited")
	}
}

func TestInternalAPI(t *testing.T) {
	e := setup(t)
	_, open, _, _ := e.fixtures()
	u := e.user("perm")
	uid := e.onboard(u)

	// Permissions, with the User's own token.
	e.expect(e.do("GET", "/users/me/permissions", u, "", ""), 422, "validation")
	r := e.do("GET", "/users/me/permissions?names=content.read,run.approve", u, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, `"permission":"content.read","scope":{"type":"platform","id":null}`) ||
		strings.Contains(r.raw, "run.approve") || r.body["suspended"] != false {
		t.Fatalf("permissions: %s", r.raw)
	}
	e.exec(`UPDATE app_user SET status = 'suspended' WHERE id = $1`, uid)
	r = e.do("GET", "/users/me/permissions?names=content.read", u, "", "")
	e.expect(r, 200, "")
	if r.body["suspended"] != true || len(r.body["items"].([]any)) != 0 {
		t.Fatalf("suspended permissions: %s", r.raw)
	}
	e.exec(`UPDATE app_user SET status = 'active' WHERE id = $1`, uid)

	// Run scope, for the forum only.
	e.expect(e.doInternal("GET", "/internal/runs/"+open+"/scope", "", "", ""), 401, "unauthenticated")
	e.expect(e.doInternal("GET", "/internal/runs/"+open+"/scope", contentToken, "", ""), 403, "forbidden")
	e.expect(e.doInternal("GET", "/internal/runs/fff-fff/scope", forumToken, "", ""), 404, "not-found")
	r = e.doInternal("GET", "/internal/runs/"+open+"/scope", forumToken, "", "")
	e.expect(r, 200, "")
	if r.body["run"].(map[string]any)["short"] != open || r.body["org"] == nil || r.body["course"] == nil {
		t.Fatalf("scope: %s", r.raw)
	}

	// Notices from the forum, idempotent.
	key := "0b1c2d3e-4f50-4a6b-8c7d-" + e.tag + "aabb"
	body := fmt.Sprintf(`{"user": %q, "kind": "forum", "ref": "thread-1"}`, uid)
	e.expect(e.doInternal("POST", "/internal/notices", forumToken, "application/json", body), 400, "malformed-request")
	r1 := e.doInternal("POST", "/internal/notices", forumToken, "application/json", body, "Idempotency-Key", key)
	e.expect(r1, 201, "")
	r2 := e.doInternal("POST", "/internal/notices", forumToken, "application/json", body, "Idempotency-Key", key)
	e.expect(r2, 201, "")
	if r1.body["id"] != r2.body["id"] || r1.body["kind"] != "forum" {
		t.Fatalf("notice replay: %s / %s", r1.raw, r2.raw)
	}
	e.expect(e.doInternal("POST", "/internal/notices", forumToken, "application/json",
		fmt.Sprintf(`{"user": %q, "kind": "forum", "ref": "thread-2"}`, uid), "Idempotency-Key", key), 422, "idempotency-key-reuse")
	e.expect(e.doInternal("POST", "/internal/notices", forumToken, "application/json",
		`{"user": "00000000-0000-4000-8000-000000000000", "kind": "forum", "ref": "t"}`, "Idempotency-Key", "1b1c2d3e-4f50-4a6b-8c7d-"+e.tag+"aabb"), 404, "not-found")
	e.expect(e.doInternal("POST", "/internal/notices", forumToken, "application/json",
		fmt.Sprintf(`{"user": %q, "kind": "run", "ref": "t"}`, uid), "Idempotency-Key", "2b1c2d3e-4f50-4a6b-8c7d-"+e.tag+"aabb"), 422, "validation")
	if e.scalar(`SELECT count(*)::text FROM notice WHERE user_id = $1 AND kind = 'forum'`, uid) != "1" {
		t.Fatal("forum notices != 1")
	}
}
