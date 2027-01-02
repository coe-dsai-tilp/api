package forum_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/forum"
	"github.com/coe-dsai-tilp/api/internal/forummigrate"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type memAttachStore struct {
	mu      sync.Mutex
	deleted []string
}

func (m *memAttachStore) PresignPut(_ context.Context, key, ct string, _ int64, _ string, ttl time.Duration) (string, time.Time, map[string]string, error) {
	return "https://s3.local/put/" + key, time.Now().Add(ttl), map[string]string{"Content-Type": ct}, nil
}

func (m *memAttachStore) PresignGet(_ context.Context, key, filename, _ string, ttl time.Duration) (string, time.Time, error) {
	return "https://s3.local/get/" + key + "?file=" + filename, time.Now().Add(ttl), nil
}

func (m *memAttachStore) DeleteObject(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted = append(m.deleted, key)
	return nil
}

// TestForumEndToEndLive exercises pgdb/src/forum migrations (roles, RLS, triggers,
// PGStore, PGIdempotencyStore on idempotency_key, forum_erase_user, forum_cleanup)
// together with the forum HTTP server and Core HTTP client.
// Runs when FORUM_E2E_DATABASE_URL is set.
func TestForumEndToEndLive(t *testing.T) {
	dsn := os.Getenv("FORUM_E2E_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_E2E_DATABASE_URL is not set")
	}
	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "pgdb", "src", "forum", "migrations")
	}
	ctx := context.Background()

	migs, err := forummigrate.Load(dir)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	ownerConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer ownerConn.Close(ctx)
	if _, err := forummigrate.Up(ctx, ownerConn, migs); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	openRole := func(role string) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse dsn: %v", err)
		}
		cfg.AfterConnect = func(c context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(c, `SET ROLE `+pgx.Identifier{role}.Sanitize())
			return err
		}
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("pool %s: %v", role, err)
		}
		t.Cleanup(pool.Close)
		return pool
	}

	appPool := openRole("forum_app")
	workerPool := openRole("forum_worker")

	const (
		ashaID  = "11111111-1111-4111-8111-111111111111"
		raviID  = "22222222-2222-4222-8222-222222222222"
		modID   = "33333333-3333-4333-8333-333333333333"
		mod2ID  = "33333333-3333-4333-8333-333333333334"
		adminID = "44444444-4444-4444-8444-444444444444"
		suspID  = "55555555-5555-4555-8555-555555555555"
		privID  = "66666666-6666-4666-8666-666666666666"
		runID   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		run2ID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		crsID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		orgID   = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		svcTok  = "forum-svc-token"
		cbTok   = "forum-cb-token"
	)

	var (
		mu       sync.Mutex
		coreDown bool
	)

	mockCore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		down := coreDown
		mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		authz := r.Header.Get("Authorization")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/users/me":
			switch authz {
			case "Bearer dev:asha":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": ashaID, "display_name": "Asha", "status": "active", "onboarding": map[string]any{"finished": true}})
			case "Bearer dev:ravi":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": raviID, "display_name": "Ravi", "status": "active", "onboarding": map[string]any{"finished": true}})
			case "Bearer dev:mod":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": modID, "display_name": "Mod", "status": "active", "onboarding": map[string]any{"finished": true}})
			case "Bearer dev:mod2":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": mod2ID, "display_name": "Mod2", "status": "active", "onboarding": map[string]any{"finished": true}})
			case "Bearer dev:admin":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": adminID, "display_name": "Admin", "status": "active", "onboarding": map[string]any{"finished": true}})
			case "Bearer dev:suspended":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": suspID, "display_name": "Sam", "status": "suspended", "onboarding": map[string]any{"finished": true}})
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case r.Method == "GET" && r.URL.Path == "/api/v1/users/me/permissions":
			grant := func(p, st, sid string) map[string]any {
				var id any
				if sid != "" {
					id = sid
				}
				return map[string]any{"permission": p, "scope": map[string]any{"type": st, "id": id}}
			}
			switch authz {
			case "Bearer dev:asha", "Bearer dev:ravi":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": false, "items": []any{
					grant("post.read", "run", runID),
					grant("post.create", "run", runID),
					grant("content.read", "run", runID),
				}})
			case "Bearer dev:mod":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": false, "items": []any{
					grant("post.read", "run", runID),
					grant("post.moderate", "run", runID),
					grant("report.handle", "run", runID),
					grant("run.write", "run", runID),
					grant("infraction.record", "run", runID),
					grant("grievance.handle", "platform", ""),
					grant("note.create", "run", runID),
					grant("note.read", "platform", ""),
				}})
			case "Bearer dev:mod2":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": false, "items": []any{
					grant("post.read", "run", runID),
					grant("post.moderate", "run", runID),
					grant("report.handle", "run", runID),
					grant("infraction.record", "run", runID),
					grant("grievance.handle", "platform", ""),
					grant("note.create", "run", runID),
				}})
			case "Bearer dev:admin":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": false, "items": []any{
					grant("note.create", "platform", ""),
					grant("note.read", "platform", ""),
				}})
			case "Bearer dev:suspended":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": true, "items": []any{}})
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/internal/runs/"):
			if authz != "Bearer "+svcTok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if strings.Contains(r.URL.Path, "run2") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run": map[string]any{"id": run2ID}, "course": map[string]any{"id": crsID}, "org": map[string]any{"id": orgID},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run": map[string]any{"id": runID}, "course": map[string]any{"id": crsID}, "org": map[string]any{"id": orgID},
			})
		case r.Method == "GET" && r.URL.Path == "/internal/permission-holders":
			if authz != "Bearer "+svcTok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"users": []string{modID, mod2ID, adminID}})
		case r.Method == "POST" && r.URL.Path == "/api/v1/users/lookup":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]string{"id": ashaID, "display_name": "Asha"},
				map[string]string{"id": raviID, "display_name": "Ravi"},
				map[string]string{"id": modID, "display_name": "Mod"},
				map[string]string{"id": mod2ID, "display_name": "Mod2"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockCore.Close()

	attachStore := &memAttachStore{}
	coreClient := forum.NewCore(mockCore.URL, svcTok, 2*time.Second)
	handler := (&forum.Server{
		Store:         forum.NewPGStore(appPool, workerPool),
		Pool:          appPool,
		ErasurePool:   workerPool,
		Verifier:      auth.Multi{Dev: true},
		Core:          coreClient,
		Pager:         web.NewPager([]byte("01234567890123456789012345678901")),
		Idempotency:   forum.NewPGIdempotencyStore(appPool),
		Attachments:   attachStore,
		CallbackToken: cbTok,
	}).Handler(nil)

	do := func(method, path, tok, body string, hdrs map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	jmap := func(rec *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad json (%d): %s", rec.Code, rec.Body.String())
		}
		return out
	}

	// F1: Discussion create (DB-backed idempotency_key), read, reply, edit, search, run short code.
	idemKey := "99999999-9999-4999-8999-999999999991"
	r := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Live PG Discussion","body":"PostgreSQL works"}`, map[string]string{"Idempotency-Key": idemKey})
	if r.Code != 201 {
		t.Fatalf("F1 create discussion: %d %s", r.Code, r.Body.String())
	}
	disc := jmap(r)
	discID := disc["id"].(string)
	discRef := disc["ref"].(string)

	// DB idempotency replay returns same thread.
	rReplay := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Live PG Discussion","body":"PostgreSQL works"}`, map[string]string{"Idempotency-Key": idemKey})
	if rReplay.Code != 201 || jmap(rReplay)["id"] != discID {
		t.Fatalf("F1 DB idempotency replay failed: %d %s", rReplay.Code, rReplay.Body.String())
	}

	// 4xx (validation) response is cached and replayed for the same key/body (matching Core's contract).
	failKey := "99999999-9999-4999-8999-999999999992"
	badReportBody := `{"type":"post_report","run":"run1","reason":"abuse","title":"Bad","body":"Spam","target":{"kind":"thread","id":"99999999-9999-4999-8999-000000000000"}}`
	if r := do("POST", "/forum/api/v1/threads", "dev:asha", badReportBody, map[string]string{"Idempotency-Key": failKey}); r.Code != 422 {
		t.Fatalf("F1 bad report expected 422, got %d %s", r.Code, r.Body.String())
	}
	if r := do("POST", "/forum/api/v1/threads", "dev:asha", badReportBody, map[string]string{"Idempotency-Key": failKey}); r.Code != 422 {
		t.Fatalf("F1 replayed 422 expected 422, got %d %s", r.Code, r.Body.String())
	}
	// Expired idempotency key can be reclaimed and reused.
	if _, err := ownerConn.Exec(ctx, `UPDATE idempotency_key SET expires_at = now() - interval '1 hour' WHERE key = $1::uuid`, failKey); err != nil {
		t.Fatalf("expire idempotency key: %v", err)
	}
	if r := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Reclaimed","body":"Works after expiry"}`, map[string]string{"Idempotency-Key": failKey}); r.Code != 201 {
		t.Fatalf("F1 expired idempotency key reclaim expected 201, got %d %s", r.Code, r.Body.String())
	}
	// Reusing an active key with a different payload returns 422 idempotency-key-reuse.
	if r := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Different","body":"Mismatch"}`, map[string]string{"Idempotency-Key": failKey}); r.Code != 422 || !strings.Contains(r.Body.String(), "idempotency-key-reuse") {
		t.Fatalf("F1 idempotency reuse mismatch expected 422 idempotency-key-reuse, got %d %s", r.Code, r.Body.String())
	}

	// Search finds the discussion (including short code run filter, status in, author, sort, and can flags).
	rSearch := do("POST", "/forum/api/v1/threads/search", "dev:ravi", `{"q":"PostgreSQL","run":"run1","status":{"in":["open","locked"]},"org":"`+orgID+`","course":"`+crsID+`","sort":"-created_at"}`, nil)
	searchItems := jmap(rSearch)["items"].([]any)
	if rSearch.Code != 200 || len(searchItems) != 1 {
		t.Fatalf("F1 search failed: %d %s", rSearch.Code, rSearch.Body.String())
	}
	if can, _ := searchItems[0].(map[string]any)["can"].(map[string]any); can == nil || can["reply"] != true {
		t.Fatalf("F1 expected can.reply=true on search result, got %v", searchItems[0])
	}

	// A run id in capitals is the same run. What names no run, or is no text, is refused.
	for path, want := range map[string]int{
		"/threads?q=PostgreSQL&run=" + runID:                  200,
		"/threads?q=PostgreSQL&run=" + strings.ToUpper(runID): 200,
		"/infractions?run=" + strings.ToUpper(runID):          200,
		"/threads?run=..":     404,
		"/infractions?run=..": 404,
		"/threads?q=%00":      422,
		"/threads?q=%ff":      422,
		"/threads?status=%00": 422,
		"/threads/%00":        404,
	} {
		r := do("GET", "/forum/api/v1"+path, "dev:ravi", "", nil)
		if r.Code != want {
			t.Errorf("GET %s: %d, want %d: %s", path, r.Code, want, r.Body.String())
		} else if strings.Contains(path, "q=PostgreSQL") && len(jmap(r)["items"].([]any)) != 1 {
			t.Errorf("GET %s: want the discussion, got %s", path, r.Body.String())
		}
	}
	if r := do("POST", "/forum/api/v1/threads/search", "dev:ravi", `{"run":"`+strings.ToUpper(runID)+`"}`, nil); r.Code != 200 || len(jmap(r)["items"].([]any)) == 0 {
		t.Errorf("search of a run in capitals: %d %s", r.Code, r.Body.String())
	}
	for path, body := range map[string]string{
		"/threads/search":                 `{"q":"a\u0000"}`,
		"/threads":                        `{"type":"discussion","run":"run1","title":"a\u0000","body":"b"}`,
		"/threads/" + discID + "/replies": `{"body":"a\u0000"}`,
	} {
		if r := do("POST", "/forum/api/v1"+path, "dev:ravi", body, nil); r.Code != 422 {
			t.Errorf("POST %s with a zero character: %d %s", path, r.Code, r.Body.String())
		}
	}

	// Reply by Ravi + edit by Ravi with ETag.
	rRep := do("POST", "/forum/api/v1/threads/"+discRef+"/replies", "dev:ravi", `{"body":"Great point"}`, nil)
	if rRep.Code != 201 {
		t.Fatalf("F1 create reply: %d %s", rRep.Code, rRep.Body.String())
	}
	repID := jmap(rRep)["id"].(string)
	repETag := rRep.Header().Get("ETag")
	rRepPatch := do("PATCH", "/forum/api/v1/replies/"+repID, "dev:ravi", `{"body":"Great point edited"}`, map[string]string{"If-Match": repETag})
	if rRepPatch.Code != 200 {
		t.Fatalf("F1 patch reply: %d %s", rRepPatch.Code, rRepPatch.Body.String())
	}

	// Non-handler Asha cannot hide Ravi's reply.
	if r := do("POST", "/forum/api/v1/replies/"+repID+"/status", "dev:asha", `{"status":"hidden"}`, map[string]string{"If-Match": rRepPatch.Header().Get("ETag")}); r.Code != 403 {
		t.Fatalf("F1 non-handler reply status expected 403, got %d %s", r.Code, r.Body.String())
	}

	// F2: post_report with reason + reported_post snapshot + self-assignment/self-handling rules.
	rRpt := do("POST", "/forum/api/v1/threads", "dev:mod", fmt.Sprintf(`{"type":"post_report","run":"run1","reason":"abuse","title":"Flag","body":"Check","target":{"kind":"reply","id":"%s"}}`, repID), nil)
	if rRpt.Code != 201 {
		t.Fatalf("F2 create post_report: %d %s", rRpt.Code, rRpt.Body.String())
	}
	rptID := jmap(rRpt)["id"].(string)
	// Reporter (mod) cannot see reported_post snapshot, cannot resolve own report, cannot record infraction from it.
	rRptMod := do("GET", "/forum/api/v1/threads/"+rptID, "dev:mod", "", nil)
	if rRptMod.Code != 200 || jmap(rRptMod)["reported_post"] != nil {
		t.Fatalf("F2 reporter should not see reported_post snapshot: %d %s", rRptMod.Code, rRptMod.Body.String())
	}
	if r := do("POST", "/forum/api/v1/threads/"+rptID+"/status", "dev:mod", `{"status":"resolved","resolution":"Self"}`, map[string]string{"If-Match": rRpt.Header().Get("ETag")}); r.Code != 403 {
		t.Fatalf("F2 reporter resolving own report expected 403, got %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/infractions", "dev:mod", fmt.Sprintf(`{"user_id":"%s","report_id":"%s","reason":"abuse","body":"Self warn"}`, raviID, rptID), nil); r.Code != 403 {
		t.Fatalf("F2 reporter recording infraction from own report expected 403, got %d %s", r.Code, r.Body.String())
	}
	// Ravi (writer of reported reply) cannot see the report.
	if r := do("GET", "/forum/api/v1/threads/"+rptID, "dev:ravi", "", nil); r.Code != 404 {
		t.Fatalf("F2 private post_report leaked to Ravi: %d", r.Code)
	}
	// Mod2 (different handler) sees reported_post snapshot, cannot assign reporter (mod), records infraction, and resolves.
	rRptMod2 := do("GET", "/forum/api/v1/threads/"+rptID, "dev:mod2", "", nil)
	if rRptMod2.Code != 200 || jmap(rRptMod2)["reported_post"] == nil {
		t.Fatalf("F2 mod2 should see reported_post snapshot: %d %s", rRptMod2.Code, rRptMod2.Body.String())
	}
	if r := do("POST", "/forum/api/v1/threads/"+rptID+"/assign", "dev:mod2", fmt.Sprintf(`{"assignee":"%s"}`, modID), map[string]string{"If-Match": rRptMod2.Header().Get("ETag")}); r.Code != 422 {
		t.Fatalf("F2 assigning report author expected 422, got %d %s", r.Code, r.Body.String())
	}
	rInf := do("POST", "/forum/api/v1/infractions", "dev:mod2", fmt.Sprintf(`{"user_id":"%s","report_id":"%s","reason":"abuse","body":"Warning"}`, raviID, rptID), nil)
	if rInf.Code != 201 {
		t.Fatalf("F2 mod2 record infraction: %d %s", rInf.Code, rInf.Body.String())
	}
	infID := jmap(rInf)["id"].(string)
	for _, q := range []string{"run=" + strings.ToUpper(runID), "user=" + raviID + "&status=active"} {
		if r := do("GET", "/forum/api/v1/infractions?"+q, "dev:mod2", "", nil); r.Code != 200 || len(jmap(r)["items"].([]any)) != 1 {
			t.Errorf("infractions?%s: want one, got %d %s", q, r.Code, r.Body.String())
		}
	}
	infETag := rInf.Header().Get("ETag")

	// Ravi appeals the infraction; mod2 (recorder) cannot see the appeal; mod overturns it.
	rAppeal := do("POST", "/forum/api/v1/threads", "dev:ravi", fmt.Sprintf(`{"type":"grievance","infraction_id":"%s","title":"Appeal","body":"Unfair"}`, infID), nil)
	if rAppeal.Code != 201 {
		t.Fatalf("F2 create appeal: %d %s", rAppeal.Code, rAppeal.Body.String())
	}
	appealID := jmap(rAppeal)["id"].(string)
	if r := do("GET", "/forum/api/v1/threads/"+appealID, "dev:mod2", "", nil); r.Code != 404 {
		t.Fatalf("F2 appeal leaked to infraction recorder: %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/infractions/"+infID+"/overturn", "dev:mod2", "", map[string]string{"If-Match": infETag}); r.Code != 403 {
		t.Fatalf("F2 recorder overturning infraction expected 403, got %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/infractions/"+infID+"/overturn", "dev:mod", "", map[string]string{"If-Match": infETag}); r.Code != 200 {
		t.Fatalf("F2 mod overturn infraction: %d %s", r.Code, r.Body.String())
	}

	// Mod2 resolves report with resolution, after checking assign event names.
	if r := do("POST", "/forum/api/v1/threads/"+rptID+"/assign", "dev:mod2", fmt.Sprintf(`{"assignee":"%s"}`, mod2ID), map[string]string{"If-Match": rRptMod2.Header().Get("ETag")}); r.Code != 200 {
		t.Fatalf("F2 mod2 assign self: %d %s", r.Code, r.Body.String())
	} else {
		rEv := do("GET", "/forum/api/v1/threads/"+rptID+"/events", "dev:mod2", "", nil)
		if rEv.Code != 200 || !strings.Contains(rEv.Body.String(), `"Mod2"`) {
			t.Fatalf("F2 events should resolve assignee name in detail: %d %s", rEv.Code, rEv.Body.String())
		}
		if r := do("POST", "/forum/api/v1/threads/"+rptID+"/status", "dev:mod2", `{"status":"resolved","resolution":"Reviewed"}`, map[string]string{"If-Match": r.Header().Get("ETag")}); r.Code != 200 {
			t.Fatalf("F2 mod2 resolve report: %d %s", r.Code, r.Body.String())
		}
	}

	// F3: content_report + mine filter.
	rCR := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"content_report","run":"run1","title":"Typo","body":"Slide 3","subject":{"type":"item","ref":"lec-03"}}`, nil)
	if rCR.Code != 201 {
		t.Fatalf("F3 content_report: %d %s", rCR.Code, rCR.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads?mine=true&type=content_report", "dev:asha", "", nil); r.Code != 200 || len(jmap(r)["items"].([]any)) != 1 {
		t.Fatalf("F3 mine filter failed: %d %s", r.Code, r.Body.String())
	}

	// F4: Suspended user grievance + internal reply isolation + events hidden from complainant.
	rGrv := do("POST", "/forum/api/v1/threads", "dev:suspended", `{"type":"grievance","title":"Appeal","body":"Please review"}`, nil)
	if rGrv.Code != 201 {
		t.Fatalf("F4 suspended grievance: %d %s", rGrv.Code, r.Body.String())
	}
	grvID := jmap(rGrv)["id"].(string)
	if r := do("GET", "/forum/api/v1/threads?type=grievance&mine=true", "dev:suspended", "", nil); r.Code != 200 || len(jmap(r)["items"].([]any)) != 1 {
		t.Fatalf("F4 suspended own grievance list expected 1 item, got %d %s", r.Code, r.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads", "dev:suspended", "", nil); r.Code != 403 {
		t.Fatalf("F4 suspended general list expected 403, got %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/threads/search", "dev:suspended", `{"type":"post_report","mine":true}`, nil); r.Code != 403 {
		t.Fatalf("F4 suspended report search expected 403, got %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/threads", "dev:suspended", `{"type":"discussion","run":"run1","title":"No","body":"Blocked"}`, nil); r.Code != 403 {
		t.Fatalf("F4 suspended discussion expected 403, got %d", r.Code)
	}
	if r := do("POST", "/forum/api/v1/threads/"+grvID+"/replies", "dev:mod", `{"body":"Internal note","internal":true}`, nil); r.Code != 201 {
		t.Fatalf("F4 mod internal reply: %d %s", r.Code, r.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads/"+grvID+"/replies", "dev:suspended", "", nil); r.Code != 200 || len(jmap(r)["items"].([]any)) != 0 {
		t.Fatalf("F4 internal reply leaked to complainant: %d %s", r.Code, r.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads/"+grvID+"/events", "dev:suspended", "", nil); r.Code != 403 {
		t.Fatalf("F4 events leaked to complainant: %d", r.Code)
	}

	// F5: staff_note picked UUID audience + 5-min edit + non-staff warning.
	rNote := do("POST", "/forum/api/v1/threads", "dev:mod", fmt.Sprintf(`{"type":"staff_note","run":"run1","audience":["%s","%s"],"title":"Staff only","body":"Sensitive"}`, mod2ID, privID), nil)
	if rNote.Code != 201 {
		t.Fatalf("F5 staff_note: %d %s", rNote.Code, rNote.Body.String())
	}
	noteMap := jmap(rNote)
	noteID := noteMap["id"].(string)
	if ws, _ := noteMap["warnings"].([]any); len(ws) != 1 {
		t.Fatalf("F5 expected 1 warning for non-staff audience member, got %v", noteMap["warnings"])
	}
	if r := do("GET", "/forum/api/v1/threads/"+noteID, "dev:mod2", "", nil); r.Code != 200 {
		t.Fatalf("F5 mod2 should read picked staff_note: %d %s", r.Code, r.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads/"+noteID, "dev:asha", "", nil); r.Code != 404 {
		t.Fatalf("F5 staff_note leaked to learner: %d", r.Code)
	}
	// Author edits staff_note within 5 minutes.
	if r := do("PATCH", "/forum/api/v1/threads/"+noteID, "dev:mod", `{"title":"Staff only edited"}`, map[string]string{"If-Match": rNote.Header().Get("ETag")}); r.Code != 200 {
		t.Fatalf("F5 author edit staff_note within 5m: %d %s", r.Code, r.Body.String())
	}

	// Changes at once with the same ETag: one is saved, the others get 412.
	race := func(name, method, path, tok, etag string, body func(i int) string) string {
		t.Helper()
		const n = 4
		recs := make([]*httptest.ResponseRecorder, n)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				recs[i] = do(method, path, tok, body(i), map[string]string{"If-Match": etag})
			}()
		}
		close(start)
		wg.Wait()
		saved, next := 0, etag
		for _, r := range recs {
			switch r.Code {
			case 200:
				saved++
				next = r.Header().Get("ETag")
			case 412:
			default:
				t.Fatalf("%s: unexpected %d %s", name, r.Code, r.Body.String())
			}
		}
		if saved != 1 {
			t.Fatalf("%s: %d of %d changes with the same ETag were saved, want 1", name, saved, n)
		}
		return next
	}
	rRace := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Race","body":"Race"}`, nil)
	racePath := "/forum/api/v1/threads/" + jmap(rRace)["id"].(string)
	rRaceRep := do("POST", racePath+"/replies", "dev:ravi", `{"body":"Race"}`, nil)
	raceRepPath := "/forum/api/v1/replies/" + jmap(rRaceRep)["id"].(string)
	rRaceGrv := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"grievance","title":"Race","body":"Race"}`, nil)
	raceGrvPath := "/forum/api/v1/threads/" + jmap(rRaceGrv)["id"].(string)
	thTag, repTag, grvTag := rRace.Header().Get("ETag"), rRaceRep.Header().Get("ETag"), rRaceGrv.Header().Get("ETag")
	for round := range 15 {
		text := func(field string) func(int) string {
			return func(i int) string { return fmt.Sprintf(`{"%s":"Round %d by %d"}`, field, round, i) }
		}
		officer := func(i int) string { return fmt.Sprintf(`{"assignee":"%s"}`, []string{modID, mod2ID}[i%2]) }
		guest := func(i int) string { return fmt.Sprintf(`{"users":["%s"]}`, []string{raviID, mod2ID}[i%2]) }
		thTag = race("edit thread", "PATCH", racePath, "dev:asha", thTag, text("title"))
		repTag = race("edit reply", "PATCH", raceRepPath, "dev:ravi", repTag, text("body"))
		grvTag = race("assign", "POST", raceGrvPath+"/assign", "dev:mod", grvTag, officer)
		grvTag = race("participants", "PUT", raceGrvPath+"/participants", "dev:mod", grvTag, guest)
	}
	race("reply status", "POST", raceRepPath+"/status", "dev:mod", repTag, func(int) string { return `{"status":"hidden"}` })
	race("grievance status", "POST", raceGrvPath+"/status", "dev:mod", grvTag, func(int) string { return `{"status":"in_progress"}` })

	// The lock finds no row for who may see a thread but not change it. That stays 403.
	if r := do("PATCH", racePath, "dev:ravi", `{"title":"Not mine"}`, map[string]string{"If-Match": thTag}); r.Code != 403 {
		t.Fatalf("edit of another's discussion expected 403, got %d %s", r.Code, r.Body.String())
	}

	// Replies and edits of one thread at once do not deadlock.
	var mixed sync.WaitGroup
	for i := range 40 {
		mixed.Add(1)
		go func() {
			defer mixed.Done()
			if i%2 == 0 {
				if r := do("POST", racePath+"/replies", "dev:ravi", `{"body":"At once"}`, nil); r.Code != 201 {
					t.Errorf("reply during edits: %d %s", r.Code, r.Body.String())
				}
			} else if r := do("PATCH", racePath, "dev:asha", fmt.Sprintf(`{"body":"Edit %d"}`, i), map[string]string{"If-Match": "*"}); r.Code != 200 {
				t.Errorf("edit during replies: %d %s", r.Code, r.Body.String())
			}
		}()
	}
	mixed.Wait()

	// F6: Attachments + worker scan_status + erasure callback (forum_erase_user) + cleanup.
	sha := strings.Repeat("b", 64)
	rAtt := do("POST", "/forum/api/v1/threads/"+discID+"/attachments", "dev:asha", `{"name":"diagram.png","content_type":"image/png","size_bytes":256,"sha256":"`+sha+`"}`, nil)
	if rAtt.Code != 201 {
		t.Fatalf("F6 create attachment: %d %s", rAtt.Code, rAtt.Body.String())
	}
	attID := jmap(rAtt)["attachment"].(map[string]any)["id"].(string)
	if r := do("GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 409 {
		t.Fatalf("F6 pending download expected 409, got %d", r.Code)
	}
	if _, err := workerPool.Exec(ctx, `UPDATE attachment SET scan_status = 'clean' WHERE id = $1::uuid`, attID); err != nil {
		t.Fatalf("F6 worker update scan_status: %v", err)
	}
	if r := do("GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 200 {
		t.Fatalf("F6 clean download expected 200, got %d %s", r.Code, r.Body.String())
	}
	if r := do("POST", "/forum/api/v1/internal/erasures", cbTok, fmt.Sprintf(`{"user":"%s"}`, raviID), nil); r.Code != 202 {
		t.Fatalf("F6 erasure callback: %d %s", r.Code, r.Body.String())
	}
	rReps := do("GET", "/forum/api/v1/threads/"+discID+"/replies", "dev:asha", "", nil)
	items := jmap(rReps)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["author_name"] != "Deleted user" {
		t.Fatalf("F6 expected Deleted user after erasure, got %s", rReps.Body.String())
	}
	if etag, _ := items[0].(map[string]any)["etag"].(string); etag == "" {
		t.Fatalf("F6 expected per-reply etag in replies list, got %s", rReps.Body.String())
	}

	// Internal notes callback on real PG: creates staff_note with Idempotency-Key & readable by picked audience.
	inKey := "99999999-9999-4999-8999-999999999993"
	inBody := fmt.Sprintf(`{"run":"run1","author":"%s","audience":["%s"],"title":"Run rejected","body":"Fix captions"}`, modID, mod2ID)
	rIN := do("POST", "/forum/api/v1/internal/notes", cbTok, inBody, map[string]string{"Idempotency-Key": inKey})
	if rIN.Code != 201 {
		t.Fatalf("internal notes live create expected 201, got %d %s", rIN.Code, rIN.Body.String())
	}
	inID := jmap(rIN)["id"].(string)
	rINReplay := do("POST", "/forum/api/v1/internal/notes", cbTok, inBody, map[string]string{"Idempotency-Key": inKey})
	if rINReplay.Code != 201 || jmap(rINReplay)["id"] != inID {
		t.Fatalf("internal notes live replay failed: %d %s", rINReplay.Code, rINReplay.Body.String())
	}
	if r := do("GET", "/forum/api/v1/threads/"+inID, "dev:mod2", "", nil); r.Code != 200 {
		t.Fatalf("mod2 should read rejected-run staff_note: %d %s", r.Code, r.Body.String())
	}

	// F7: Core outage fails closed (503).
	mu.Lock()
	coreDown = true
	mu.Unlock()
	if r := do("GET", "/forum/api/v1/threads", "dev:asha", "", nil); r.Code != 503 {
		t.Fatalf("F7 Core outage expected 503, got %d", r.Code)
	}
	mu.Lock()
	coreDown = false
	mu.Unlock()

	// Retention cleanup using forum_cleanup().
	if _, err := ownerConn.Exec(ctx, `UPDATE thread_type SET retention_days = 1 WHERE type IN ('discussion', 'post_report')`); err != nil {
		t.Fatalf("set retention_days: %v", err)
	}
	if _, err := ownerConn.Exec(ctx, `UPDATE thread SET status = 'removed' WHERE id = $1::uuid`, discID); err != nil {
		t.Fatalf("remove discussion: %v", err)
	}
	if _, err := ownerConn.Exec(ctx, `UPDATE thread SET closed_at = now() - interval '2 days' WHERE id IN ($1::uuid, $2::uuid)`, discID, rptID); err != nil {
		t.Fatalf("age threads: %v", err)
	}
	var deletedThreads int
	if err := workerPool.QueryRow(ctx, `SELECT forum_cleanup()`).Scan(&deletedThreads); err != nil || deletedThreads != 2 {
		t.Fatalf("forum_cleanup expected n=2 err=nil, got n=%d err=%v", deletedThreads, err)
	}
	var purged string
	if err := workerPool.QueryRow(ctx, `SELECT string_agg(payload->>'storage_key', ' ') FROM outbox WHERE kind = 'attachment.purge'`).Scan(&purged); err != nil || !strings.Contains(purged, attID) {
		t.Fatalf("expected attachment.purge for %s, got %q, %v", attID, purged, err)
	}
}

// lossyConn loses the answer to a commit, once the armed flag is set.
type lossyConn struct {
	net.Conn
	armed *atomic.Bool
	lose  atomic.Bool
}

func (c *lossyConn) Write(b []byte) (int, error) {
	if c.armed.Load() && bytes.Contains(b, []byte("commit")) {
		c.lose.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *lossyConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && c.lose.Load() {
		c.armed.Store(false)
		_ = c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

// When the connection is lost during a commit, the thread may be saved, so a retry with
// the same key does not make a second one. When the database refuses the commit, nothing
// is saved, and a retry runs again.
func TestThreadWhoseCommitFails(t *testing.T) {
	dsn := os.Getenv("FORUM_E2E_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_E2E_DATABASE_URL is not set")
	}
	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "pgdb", "src", "forum", "migrations")
	}
	ctx := context.Background()
	migs, err := forummigrate.Load(dir)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	owner, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer owner.Close(ctx)
	if _, err := forummigrate.Up(ctx, owner, migs); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.AfterConnect = func(c context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(c, `SET ROLE forum_app`)
		return err
	}
	keys, err := pgxpool.NewWithConfig(ctx, cfg) // the keys have a pool that loses nothing
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer keys.Close()
	var armed atomic.Bool
	lossy := cfg.Copy()
	lossy.ConnConfig.TLSConfig, lossy.ConnConfig.Fallbacks = nil, nil
	dial := lossy.ConnConfig.DialFunc
	lossy.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lossyConn{Conn: c, armed: &armed}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, lossy)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	const (
		user = "0b0b0b0b-0b0b-4b0b-8b0b-0b0b0b0b0b01"
		run  = "0b0b0b0b-0b0b-4b0b-8b0b-0b0b0b0b0b02"
	)
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch r.URL.Path {
		case "/api/v1/users/me":
			out = map[string]any{"id": user, "display_name": "Asha", "status": "active", "onboarding": map[string]any{"finished": true}}
		case "/api/v1/users/me/permissions":
			items := []any{}
			for _, p := range []string{"post.read", "post.create"} {
				items = append(items, map[string]any{"permission": p, "scope": map[string]any{"type": "run", "id": run}})
			}
			out = map[string]any{"suspended": false, "items": items}
		default:
			out = map[string]any{"run": map[string]any{"id": run}, "course": map[string]any{"id": run}, "org": map[string]any{"id": run}}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer core.Close()
	h := (&forum.Server{
		Store:       forum.NewPGStore(pool, nil),
		Pool:        pool,
		Verifier:    auth.Multi{Dev: true},
		Core:        forum.NewCore(core.URL, "svc", 10*time.Second),
		Pager:       web.NewPager([]byte("01234567890123456789012345678901")),
		Idempotency: forum.NewPGIdempotencyStore(keys),
	}).Handler(nil)
	create := func(title, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/forum/api/v1/threads", strings.NewReader(`{"type":"discussion","run":"`+run+`","title":"`+title+`","body":"b"}`))
		req.Header.Set("Authorization", "Bearer dev:asha")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	threads := func(title string) (n int) {
		t.Helper()
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM thread WHERE run_id = $1 AND title = $2`, run, title).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	const lost, refused = "0b0b0b0b-0b0b-4b0b-8b0b-0b0b0b0b0b03", "0b0b0b0b-0b0b-4b0b-8b0b-0b0b0b0b0b04"
	armed.Store(true)
	if r := create("Lost", lost); r.Code != 500 || armed.Load() {
		t.Fatalf("a lost commit: %d %s", r.Code, r.Body.String())
	}
	if n := threads("Lost"); n != 1 {
		t.Fatalf("threads = %d, want 1: the commit was not saved", n)
	}
	if r := create("Lost", lost); r.Code != 409 || !strings.Contains(r.Body.String(), "idempotency-in-progress") {
		t.Errorf("the retry: %d %s, want idempotency-in-progress", r.Code, r.Body.String())
	}
	if n := threads("Lost"); n != 1 {
		t.Errorf("threads after the retry = %d, want 1", n)
	}

	// A trigger that runs at the commit refuses it, until it is dropped.
	if _, err := owner.Exec(ctx, `CREATE FUNCTION refuse_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE CONSTRAINT TRIGGER refuse_test AFTER INSERT ON thread DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.title = 'Refused') EXECUTE FUNCTION refuse_test()`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = owner.Exec(ctx, `DROP FUNCTION IF EXISTS refuse_test() CASCADE`) }()
	if r := create("Refused", refused); r.Code != 500 || threads("Refused") != 0 {
		t.Fatalf("a refused commit: %d %s", r.Code, r.Body.String())
	}
	if _, err := owner.Exec(ctx, `DROP FUNCTION refuse_test() CASCADE`); err != nil {
		t.Fatal(err)
	}
	if r := create("Refused", refused); r.Code != 201 || threads("Refused") != 1 {
		t.Errorf("the retry of a refused commit: %d %s", r.Code, r.Body.String())
	}
}

// TestSlowCoreLeavesTheDatabaseFree sends more calls than the pool has connections while
// Core is slow. /healthz needs a connection too, and must not wait for Core.
func TestSlowCoreLeavesTheDatabaseFree(t *testing.T) {
	dsn := os.Getenv("FORUM_E2E_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_E2E_DATABASE_URL is not set")
	}
	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "pgdb", "src", "forum", "migrations")
	}
	ctx := context.Background()
	migs, err := forummigrate.Load(dir)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	owner, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer owner.Close(ctx)
	if _, err := forummigrate.Up(ctx, owner, migs); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = 4
	cfg.AfterConnect = func(c context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(c, `SET ROLE forum_app`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	const (
		staff = "0a0a0a0a-0a0a-4a0a-8a0a-0a0a0a0a0a01"
		user  = "0a0a0a0a-0a0a-4a0a-8a0a-0a0a0a0a0a02" // only Core knows the name
		run   = "0a0a0a0a-0a0a-4a0a-8a0a-0a0a0a0a0a03"
		delay = time.Second
	)
	var waiting atomic.Int32
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var out any
		switch r.URL.Path {
		case "/api/v1/users/me":
			out = map[string]any{"id": staff, "display_name": "Mod", "status": "active", "onboarding": map[string]any{"finished": true}}
		case "/api/v1/users/me/permissions":
			items := []any{}
			for _, p := range []string{"post.read", "note.create", "infraction.record"} {
				items = append(items, map[string]any{"permission": p, "scope": map[string]any{"type": "platform"}})
			}
			out = map[string]any{"suspended": false, "items": items}
		case "/internal/permission-holders":
			out = map[string]any{"users": []string{staff}}
		case "/api/v1/users/lookup":
			out = map[string]any{"items": []any{map[string]string{"id": user, "display_name": "Ravi"}}}
		default:
			out = map[string]any{"run": map[string]any{"id": run}, "course": map[string]any{"id": run}, "org": map[string]any{"id": run}}
		}
		if !strings.HasPrefix(r.URL.Path, "/api/v1/users/me") {
			waiting.Add(1)
			time.Sleep(delay)
			waiting.Add(-1)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer core.Close()
	h := (&forum.Server{
		Store:       forum.NewPGStore(pool, nil),
		Pool:        pool,
		Verifier:    auth.Multi{Dev: true},
		Core:        forum.NewCore(core.URL, "svc", 10*time.Second),
		Pager:       web.NewPager([]byte("01234567890123456789012345678901")),
		Idempotency: forum.NewPGIdempotencyStore(pool),
	}).Handler(nil)
	do := func(method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer dev:mod")
		req.Header.Set("Idempotency-Key", key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	calls := []struct {
		method, path, body, answer string
		want                       int
	}{
		{"GET", "threads?run=cs1", "", "", 200},
		{"GET", "infractions?run=cs1", "", "", 200},
		{"POST", "infractions", `{"user_id":"` + user + `","reason":"abuse","body":"Spam"}`, `"user_name":"Ravi"`, 201},
		{"POST", "threads", `{"type":"staff_note","run":"` + run + `","title":"Note","body":"Note","audience":["` + user + `"]}`, "holds no staff permission", 201},
	}
	var wg sync.WaitGroup
	for i := range 48 {
		c := calls[i%len(calls)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("0a0a0a0a-0a0a-4a0a-8a0a-%012d", i)
			if r := do(c.method, "/forum/api/v1/"+c.path, c.body, key); r.Code != c.want || !strings.Contains(r.Body.String(), c.answer) {
				t.Errorf("%s %s: %d %s", c.method, c.path, r.Code, r.Body.String())
			}
		}()
	}
	for end := time.Now().Add(5 * time.Second); waiting.Load() < 4 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	r := do("GET", "/healthz", "", "")
	took := time.Since(start)
	t.Logf("/healthz took %v with %d calls waiting for Core", took, waiting.Load())
	if r.Code != 200 || took > delay/2 {
		t.Errorf("/healthz: %d after %v", r.Code, took)
	}
	wg.Wait()
}
