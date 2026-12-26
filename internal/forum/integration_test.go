package forum_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/forum"
	"github.com/coe-dsai-tilp/api/internal/forummigrate"
	"github.com/coe-dsai-tilp/api/internal/forumworker"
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

// TestForumEndToEndLive exercises the real PostgreSQL 18 schema (roles, RLS,
// triggers, PGStore, PGIdempotencyStore, ErasurePool) together with the HTTP
// server, Core HTTP client, and forumworker outbox/cleanup/purge pipeline.
// Runs when FORUM_E2E_DATABASE_URL is set.
func TestForumEndToEndLive(t *testing.T) {
	dsn := os.Getenv("FORUM_E2E_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_E2E_DATABASE_URL is not set")
	}
	ctx := context.Background()

	// Apply all forum migrations as owner.
	migs, err := forummigrate.Load(filepath.Join("..", "..", "forum", "migrations"))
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
		adminID = "44444444-4444-4444-8444-444444444444"
		suspID  = "55555555-5555-4555-8555-555555555555"
		runID   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		run2ID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		crsID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		orgID   = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		svcTok  = "forum-svc-token"
		cbTok   = "forum-cb-token"
	)

	var (
		mu         sync.Mutex
		coreDown   bool
		notices    []map[string]string
		noticeKeys = map[string]map[string]string{}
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
				_ = json.NewEncoder(w).Encode(map[string]any{"id": ashaID, "display_name": "Asha", "status": "active"})
			case "Bearer dev:ravi":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": raviID, "display_name": "Ravi", "status": "active"})
			case "Bearer dev:mod":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": modID, "display_name": "Mod", "status": "active"})
			case "Bearer dev:admin":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": adminID, "display_name": "Admin", "status": "active"})
			case "Bearer dev:suspended":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": suspID, "display_name": "Sam", "status": "suspended"})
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
					grant("grievance.handle", "platform", ""),
					grant("note.read", "platform", ""),
					grant("note.write", "platform", ""),
					grant("run.approve", "platform", ""),
				}})
			case "Bearer dev:admin":
				_ = json.NewEncoder(w).Encode(map[string]any{"suspended": false, "items": []any{
					grant("note.read", "platform", ""),
					grant("note.write", "platform", ""),
					grant("user.suspend", "platform", ""),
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
		case r.Method == "POST" && r.URL.Path == "/api/v1/users/lookup":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]string{"id": ashaID, "display_name": "Asha"},
				map[string]string{"id": raviID, "display_name": "Ravi"},
				map[string]string{"id": modID, "display_name": "Mod"},
			}})
		case r.Method == "POST" && r.URL.Path == "/internal/notices":
			if authz != "Bearer "+svcTok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			key := r.Header.Get("Idempotency-Key")
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if prev, exists := noticeKeys[key]; exists {
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(prev)
				return
			}
			noticeKeys[key] = body
			notices = append(notices, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": key, "kind": "forum", "text": "activity"})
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

	// F1: Discussion create (with DB-backed Idempotency-Key), read, reply, edit, search.
	idemKey := "99999999-9999-4999-8999-999999999991"
	r := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Live PG Discussion","body":"PostgreSQL works"}`, map[string]string{"Idempotency-Key": idemKey})
	if r.Code != 201 {
		t.Fatalf("F1 create discussion: %d %s", r.Code, r.Body.String())
	}
	disc := jmap(r)
	discID := disc["id"].(string)
	discRef := disc["ref"].(string)
	discETag := r.Header().Get("ETag")

	// DB idempotency replay returns same thread.
	rReplay := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"run1","title":"Live PG Discussion","body":"PostgreSQL works"}`, map[string]string{"Idempotency-Key": idemKey})
	if rReplay.Code != 201 || jmap(rReplay)["id"] != discID {
		t.Fatalf("F1 DB idempotency replay failed: %d %s", rReplay.Code, rReplay.Body.String())
	}

	// Search finds the discussion.
	rSearch := do("POST", "/forum/api/v1/threads/search", "dev:ravi", `{"q":"PostgreSQL"}`, nil)
	if rSearch.Code != 200 || len(jmap(rSearch)["items"].([]any)) != 1 {
		t.Fatalf("F1 search failed: %d %s", rSearch.Code, rSearch.Body.String())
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

	// Non-handler Asha cannot hide Ravi's reply (trigger hardening check through HTTP!).
	if r := do("POST", "/forum/api/v1/replies/"+repID+"/status", "dev:asha", `{"status":"hidden"}`, map[string]string{"If-Match": rRepPatch.Header().Get("ETag")}); r.Code != 403 {
		t.Fatalf("F1 non-handler reply status expected 403, got %d %s", r.Code, r.Body.String())
	}

	// F2: post_report with missing target -> 422 (hardening fix), valid target -> 201, Ravi cannot see Asha's report.
	if r := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"post_report","run":"run1","title":"Bad","body":"Spam","target":{"kind":"thread","id":"99999999-9999-4999-8999-000000000000"}}`, nil); r.Code != 422 {
		t.Fatalf("F2 missing target expected 422, got %d %s", r.Code, r.Body.String())
	}
	rRpt := do("POST", "/forum/api/v1/threads", "dev:asha", fmt.Sprintf(`{"type":"post_report","run":"run1","title":"Flag","body":"Check","target":{"kind":"thread","id":"%s"}}`, discID), nil)
	if rRpt.Code != 201 {
		t.Fatalf("F2 create post_report: %d %s", rRpt.Code, rRpt.Body.String())
	}
	rptID := jmap(rRpt)["id"].(string)
	if r := do("GET", "/forum/api/v1/threads/"+rptID, "dev:ravi", "", nil); r.Code != 404 {
		t.Fatalf("F2 private post_report leaked to Ravi: %d", r.Code)
	}
	// Mod resolves report with resolution.
	rRptStatus := do("POST", "/forum/api/v1/threads/"+rptID+"/status", "dev:mod", `{"status":"resolved","resolution":"Reviewed"}`, map[string]string{"If-Match": rRpt.Header().Get("ETag")})
	if rRptStatus.Code != 200 {
		t.Fatalf("F2 mod resolve report: %d %s", rRptStatus.Code, rRptStatus.Body.String())
	}

	// F3: content_report.
	rCR := do("POST", "/forum/api/v1/threads", "dev:asha", `{"type":"content_report","run":"run1","title":"Typo","body":"Slide 3","subject":{"type":"item","ref":"lec-03"}}`, nil)
	if rCR.Code != 201 {
		t.Fatalf("F3 content_report: %d %s", rCR.Code, rCR.Body.String())
	}

	// F4: Suspended user grievance + internal reply isolation + events hidden from complainant.
	rGrv := do("POST", "/forum/api/v1/threads", "dev:suspended", `{"type":"grievance","title":"Appeal","body":"Please review"}`, nil)
	if rGrv.Code != 201 {
		t.Fatalf("F4 suspended grievance: %d %s", rGrv.Code, rGrv.Body.String())
	}
	grvID := jmap(rGrv)["id"].(string)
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

	// F5: staff_note audience isolation.
	rNote := do("POST", "/forum/api/v1/threads", "dev:admin", `{"type":"staff_note","audience":"admins","title":"Admin only","body":"Sensitive"}`, nil)
	if rNote.Code != 201 {
		t.Fatalf("F5 admin staff_note: %d %s", rNote.Code, rNote.Body.String())
	}
	noteID := jmap(rNote)["id"].(string)
	if r := do("GET", "/forum/api/v1/threads/"+noteID, "dev:mod", "", nil); r.Code != 404 {
		t.Fatalf("F5 admins staff_note leaked to mod: %d", r.Code)
	}
	if r := do("GET", "/forum/api/v1/threads/"+noteID, "dev:admin", "", nil); r.Code != 200 {
		t.Fatalf("F5 admin cannot read own staff_note: %d", r.Code)
	}

	// F6: Attachments + worker scan_status + erasure callback + cleanup purge.
	sha := strings.Repeat("b", 64)
	rAtt := do("POST", "/forum/api/v1/threads/"+discID+"/attachments", "dev:asha", `{"name":"diagram.png","content_type":"image/png","size_bytes":256,"sha256":"`+sha+`"}`, nil)
	if rAtt.Code != 201 {
		t.Fatalf("F6 create attachment: %d %s", rAtt.Code, rAtt.Body.String())
	}
	attID := jmap(rAtt)["attachment"].(map[string]any)["id"].(string)
	if r := do("GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 409 {
		t.Fatalf("F6 pending download expected 409, got %d", r.Code)
	}
	// Worker marks attachment clean.
	if _, err := workerPool.Exec(ctx, `UPDATE attachment SET scan_status = 'clean' WHERE id = $1::uuid`, attID); err != nil {
		t.Fatalf("F6 worker update scan_status: %v", err)
	}
	if r := do("GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 200 {
		t.Fatalf("F6 clean download expected 200, got %d %s", r.Code, r.Body.String())
	}
	// Erasure callback runs via ErasurePool (forum_worker role).
	if r := do("POST", "/forum/api/v1/internal/erasures", cbTok, fmt.Sprintf(`{"user":"%s"}`, raviID), nil); r.Code != 202 {
		t.Fatalf("F6 erasure callback: %d %s", r.Code, r.Body.String())
	}
	// Erased user shows "Deleted user" in thread/reply lookup.
	rReps := do("GET", "/forum/api/v1/threads/"+discID+"/replies", "dev:asha", "", nil)
	items := jmap(rReps)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["author_name"] != "Deleted user" {
		t.Fatalf("F6 expected Deleted user after erasure, got %s", rReps.Body.String())
	}

	// Silence unused variable warning.
	_ = discETag

	// F7: Core outage fails closed (503), worker retries and delivers when Core recovers.
	mu.Lock()
	coreDown = true
	mu.Unlock()
	if r := do("GET", "/forum/api/v1/threads", "dev:asha", "", nil); r.Code != 503 {
		t.Fatalf("F7 Core outage expected 503, got %d", r.Code)
	}

	worker := &forumworker.Worker{
		DB:      &forumworker.PGDB{Pool: workerPool},
		Core:    coreClient,
		Storage: attachStore,
		Cfg:     forumworker.Config{BatchSize: 50, MaxAttempts: 5, LockLease: time.Minute, BaseBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond},
	}
	if _, err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("F7 worker outage pass: %v", err)
	}
	// Make rows immediately eligible and restore Core.
	if _, err := workerPool.Exec(ctx, `UPDATE outbox SET next_attempt_at = now() WHERE sent_at IS NULL`); err != nil {
		t.Fatalf("F7 reset backoff: %v", err)
	}
	mu.Lock()
	coreDown = false
	mu.Unlock()
	if _, err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("F7 worker recovery pass: %v", err)
	}
	var pending int
	if err := workerPool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE sent_at IS NULL`).Scan(&pending); err != nil {
		t.Fatalf("F7 count pending: %v", err)
	}
	if pending != 0 {
		t.Fatalf("F7 expected all outbox rows sent after recovery, %d pending", pending)
	}
	mu.Lock()
	sentCount := len(notices)
	mu.Unlock()
	if sentCount == 0 {
		t.Fatal("F7 expected worker to deliver Notices to Core")
	}

	// Verify retention cleanup respects live post_report FK references, then
	// deletes both report and target thread and purges attachments once both expire.
	if _, err := ownerConn.Exec(ctx, `UPDATE thread_type SET retention_days = 1 WHERE type IN ('discussion', 'post_report')`); err != nil {
		t.Fatalf("set retention_days: %v", err)
	}
	if _, err := ownerConn.Exec(ctx, `UPDATE thread SET status = 'removed' WHERE id = $1::uuid`, discID); err != nil {
		t.Fatalf("remove discussion: %v", err)
	}
	if _, err := ownerConn.Exec(ctx, `UPDATE thread SET closed_at = now() - interval '2 days' WHERE id = $1::uuid`, discID); err != nil {
		t.Fatalf("age discussion: %v", err)
	}
	// While rptID is still retained, cleanup succeeds without FK error and keeps discID.
	deletedThreads, err := (&forumworker.PGDB{Pool: workerPool}).CleanupExpired(ctx)
	if err != nil || deletedThreads != 0 {
		t.Fatalf("cleanup while report active expected n=0 err=nil, got n=%d err=%v", deletedThreads, err)
	}
	// Once the report also expires, cleanup deletes both report & discussion and queues attachment.purge.
	if _, err := ownerConn.Exec(ctx, `UPDATE thread SET closed_at = now() - interval '2 days' WHERE id = $1::uuid`, rptID); err != nil {
		t.Fatalf("age report: %v", err)
	}
	deletedThreads, err = (&forumworker.PGDB{Pool: workerPool}).CleanupExpired(ctx)
	if err != nil || deletedThreads != 2 {
		t.Fatalf("cleanup expired failed: expected n=2 err=nil, got n=%d err=%v", deletedThreads, err)
	}
	if _, err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("worker purge pass: %v", err)
	}
	attachStore.mu.Lock()
	purged := append([]string(nil), attachStore.deleted...)
	attachStore.mu.Unlock()
	if len(purged) != 1 || !strings.Contains(purged[0], attID) {
		t.Fatalf("expected attachment.purge for %s, got %v", attID, purged)
	}
}
