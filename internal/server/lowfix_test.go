package server

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// A refused course search is logged and carries the browser headers.
func TestRefusedSearchKeepsMiddleware(t *testing.T) {
	var log bytes.Buffer
	h := New(Deps{Log: slog.New(slog.NewTextHandler(&log, nil)), Pager: web.NewPager([]byte("k")),
		CourseSearchRateLimit: 1, CORSOrigins: []string{"https://ui.example"}})
	var rec *httptest.ResponseRecorder
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/courses/search", nil)
		req.Header.Set("Origin", "https://ui.example")
		req.Header.Set("Content-Type", "text/plain")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
	if rec.Code != 429 || rec.Header().Get("Access-Control-Allow-Origin") != "https://ui.example" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
	}
	if !strings.Contains(log.String(), "429") {
		t.Fatalf("429 not logged:\n%s", log.String())
	}
}

func TestLowFindings(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	admin, stranger := e.user("admin"), e.user("stranger")
	e.onboardMemberC(admin)
	e.onboardMemberC(stranger)
	e.grantRole(admin, "platform_admin", "")

	// L7: platform_admin keeps role.update.
	e.expect(e.do("PUT", "/roles/platform_admin", admin, "application/json", `{"permissions": []}`), 422, "validation")

	// L9: an unknown Org kind is refused, not a 500.
	role := "org_maker_" + e.tag
	e.exec(`INSERT INTO role (name, permissions) VALUES ($1, '["org.create"]')`, role)
	e.grantRole(admin, role, "")
	e.expect(e.do("POST", "/orgs", admin, "application/json", `{"name": "X", "kind": "club"}`), 422, "validation")

	// L3: the schedule names only what the outline shows.
	e.exec(`UPDATE run SET current_rev = 2, revisions = revisions || jsonb_build_array(jsonb_build_object(
		'rev_no', 2, 'item_ids', revisions #> '{0,item_ids}',
		'schedule', jsonb_build_object(revisions #>> '{0,item_ids,0}', '{}'::jsonb, revisions #>> '{0,item_ids,1}', '{}'::jsonb),
		'manifest', jsonb_build_object('items', jsonb_build_array(
			jsonb_build_object('item_id', revisions #>> '{0,item_ids,1}', 'flags', '{"hidden": true}'::jsonb)))))
		WHERE name = 'Open' AND course_id = (SELECT id FROM course WHERE slug = $1)`, slug)
	r := e.do("GET", "/runs/"+open+"/schedule", "", "", "")
	e.expect(r, 200, "")
	if len(r.body) != 1 {
		t.Fatalf("anonymous schedule: %s", r.raw)
	}

	// L1: a hidden Course does not show that it has a question bank.
	bank := "/courses/" + slug + "/question-bank"
	e.expect(e.do("GET", bank, stranger, "", ""), 403, "forbidden")
	e.exec(`UPDATE run SET status = 'draft' WHERE course_id = (SELECT id FROM course WHERE slug = $1)`, slug)
	e.expect(e.do("GET", bank, stranger, "", ""), 404, "not-found")
	e.expect(e.do("GET", bank+"/versions", stranger, "", ""), 404, "not-found")
}
