package forum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	testUserA = "11111111-1111-4111-8111-111111111111"
	testUserB = "22222222-2222-4222-8222-222222222222"
	testRunID = "33333333-3333-4333-8333-333333333333"
	testCrsID = "44444444-4444-4444-8444-444444444444"
	testOrgID = "55555555-5555-4555-8555-555555555555"
	testKey   = "66666666-6666-4666-8666-666666666666"
)

func TestCoreCallerSuccessAndSuspended(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/users/me":
			if got := r.Header.Get("Authorization"); got == "Bearer tok-ok" {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": testUserA, "display_name": "Asha", "status": "active", "onboarding": map[string]any{"finished": true}})
				return
			}
			if got := r.Header.Get("Authorization"); got == "Bearer tok-susp" {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": testUserB, "display_name": "Ravi", "status": "suspended", "onboarding": map[string]any{"finished": true}})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/api/v1/users/me/permissions":
			if r.Header.Get("Authorization") == "Bearer tok-susp" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"suspended": true,
					"items": []any{
						map[string]any{"permission": "post.create", "scope": map[string]any{"type": "run", "id": testRunID}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"suspended": false,
				"items": []any{
					map[string]any{"permission": "post.create", "scope": map[string]any{"type": "run", "id": testRunID}},
					map[string]any{"permission": "grievance.handle", "scope": map[string]any{"type": "platform", "id": nil}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewCore(srv.URL, "svc-token", time.Second)
	caller, grants, err := c.Caller(context.Background(), "tok-ok", []string{"post.create", "grievance.handle"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if caller.ID != testUserA || caller.DisplayName != "Asha" || caller.Suspended {
		t.Fatalf("unexpected caller: %+v", caller)
	}
	if len(grants) != 2 {
		t.Fatalf("expected 2 grants, got %d", len(grants))
	}

	// Suspended user must have empty grants even if Core accidentally included one.
	caller, grants, err = c.Caller(context.Background(), "tok-susp", []string{"post.create"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !caller.Suspended || len(grants) != 0 {
		t.Fatalf("expected suspended caller with 0 grants, got %+v %+v", caller, grants)
	}

	// Invalid token -> ErrCoreUnauthenticated.
	if _, _, err := c.Caller(context.Background(), "tok-bad", []string{"post.create"}); !errors.Is(err, ErrCoreUnauthenticated) {
		t.Fatalf("expected ErrCoreUnauthenticated, got %v", err)
	}
}

func TestCoreCallerFailuresFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		wantErr error
	}{
		{
			name: "erased status code 410",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusGone)
				_ = json.NewEncoder(w).Encode(map[string]string{"type": "https://commons.example/problems/user-erased"})
			},
			wantErr: ErrCoreUserErased,
		},
		{
			name: "user-suspended problem",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"type": "https://commons.example/problems/user-suspended"})
			},
			wantErr: ErrCoreUserSuspended,
		},
		{
			name: "malformed json",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("{not-json"))
			},
			wantErr: ErrCoreUnavailable,
		},
		{
			name: "missing user id",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"display_name":"Nobody"}`))
			},
			wantErr: ErrCoreUnavailable,
		},
		{
			name: "missing on-boarding state",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": testUserA, "display_name": "Asha", "status": "active", "items": []any{}})
			},
			wantErr: ErrCoreUnavailable,
		},
		{
			name: "redirect refused",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
			},
			wantErr: ErrCoreUnavailable,
		},
		{
			name: "500 outage",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantErr: ErrCoreUnavailable,
		},
		{
			name: "invalid permission scope",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/users/me" {
					_ = json.NewEncoder(w).Encode(map[string]any{"id": testUserA, "display_name": "Asha", "onboarding": map[string]any{"finished": true}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []any{map[string]any{"permission": "post.read", "scope": map[string]any{"type": "run", "id": nil}}},
				})
			},
			wantErr: ErrCoreUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			c := NewCore(srv.URL, "svc-token", time.Second)
			_, _, err := c.Caller(context.Background(), "tok", []string{"post.read"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCoreCallerOnboarding(t *testing.T) {
	for _, finished := range []bool{true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": testUserA, "status": "active", "onboarding": map[string]any{"finished": finished}, "items": []any{}})
		}))
		caller, _, err := NewCore(srv.URL, "svc-token", time.Second).Caller(context.Background(), "tok", []string{"post.read"})
		srv.Close()
		if err != nil || caller.Onboarding == finished {
			t.Errorf("finished %v: got %+v, %v", finished, caller, err)
		}
	}
}

func TestCoreCheckRunVisible(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/runs/"+testRunID || r.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}))
	defer srv.Close()
	c := NewCore(srv.URL, "svc-token", time.Second)
	if err := c.CheckRunVisible(context.Background(), "tok", testRunID); err != nil {
		t.Errorf("a visible run: %v", err)
	}
	var ce *CoreError
	if err := c.CheckRunVisible(context.Background(), "tok", testOrgID); !errors.As(err, &ce) || ce.Status != 404 {
		t.Errorf("a hidden run: %v", err)
	}
	// These would make another path of it.
	for _, run := range []string{".", ".."} {
		if _, err := c.RunScope(context.Background(), run, ""); !errors.As(err, &ce) || ce.Status != 404 {
			t.Errorf("run %q: %v", run, err)
		}
	}
}

func TestCoreTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := NewCore(srv.URL, "svc-token", 40*time.Millisecond)
	if _, _, err := c.Caller(context.Background(), "tok", []string{"post.read"}); !errors.Is(err, ErrCoreUnavailable) {
		t.Fatalf("expected ErrCoreUnavailable on timeout, got %v", err)
	}
}

func TestCoreRunScopeUsesRootInternalPath(t *testing.T) {
	var gotPath, gotAuth, gotReqID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotReqID = r.Header.Get("X-Request-Id")
		if r.URL.Path == "/internal/runs/missing/scope" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"type": "https://commons.example/problems/not-found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"run":    map[string]any{"id": testRunID, "short": "r1", "name": "Run 1"},
			"course": map[string]any{"id": testCrsID},
			"org":    map[string]any{"id": testOrgID},
		})
	}))
	defer srv.Close()

	c := NewCore(srv.URL, "forum-secret", time.Second)
	scope, err := c.RunScope(context.Background(), testRunID, "req-123456")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/internal/runs/"+testRunID+"/scope" {
		t.Fatalf("expected root internal path, got %q", gotPath)
	}
	if gotAuth != "Bearer forum-secret" || gotReqID != "req-123456" {
		t.Fatalf("unexpected headers auth=%q req=%q", gotAuth, gotReqID)
	}
	if scope.Run.ID != testRunID || scope.Course.ID != testCrsID || scope.Org.ID != testOrgID {
		t.Fatalf("unexpected scope: %+v", scope)
	}

	var ce *CoreError
	_, err = c.RunScope(context.Background(), "missing", "req-1")
	if !errors.As(err, &ce) || ce.Status != http.StatusNotFound {
		t.Fatalf("expected 404 CoreError, got %v", err)
	}
}

func TestCoreLookupNamesBatchesAndDeduplicates(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v1/users/lookup" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer forum-secret" {
			t.Fatalf("missing service bearer")
		}
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(req.IDs) > 100 {
			t.Fatalf("batch exceeded 100: %d", len(req.IDs))
		}
		items := make([]UserName, 0, len(req.IDs))
		for _, id := range req.IDs {
			items = append(items, UserName{ID: id, DisplayName: "User"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	}))
	defer srv.Close()

	c := NewCore(srv.URL, "forum-secret", time.Second)
	// Empty / invalid list makes zero calls.
	got, err := c.LookupNames(context.Background(), []string{"not-a-uuid", ""})
	if err != nil || len(got) != 0 || calls != 0 {
		t.Fatalf("expected no calls, got err=%v len=%d calls=%d", err, len(got), calls)
	}

	ids := make([]string, 0, 106)
	for i := 1; i <= 105; i++ {
		ids = append(ids, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	ids = append(ids, strings.ToUpper(ids[0])) // duplicate
	got, err = c.LookupNames(context.Background(), ids)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 || len(got) != 105 {
		t.Fatalf("expected 2 batches & 105 unique users, got calls=%d len=%d", calls, len(got))
	}
}

func TestCoreSendNoticeUsesRootInternalPathAndIdempotencyKey(t *testing.T) {
	var gotPath, gotKey string
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"id":         testUserB,
			"kind":       "forum",
			"text":       "There is new activity for you in the forum.",
			"created_at": "2026-12-27T00:00:00+05:30",
		})
	}))
	defer srv.Close()

	c := NewCore(srv.URL, "forum-secret", time.Second)
	n, err := c.SendNotice(context.Background(), testKey, testUserA, "DIS-2026-000001")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/internal/notices" {
		t.Fatalf("expected /internal/notices, got %q", gotPath)
	}
	if gotKey != testKey || gotBody["kind"] != "forum" || gotBody["user"] != testUserA {
		t.Fatalf("unexpected notice request key=%q body=%v", gotKey, gotBody)
	}
	if n.Kind != "forum" || n.ID != testUserB {
		t.Fatalf("unexpected notice response: %+v", n)
	}
	if _, err := c.SendNotice(context.Background(), "bad-key", testUserA, "DIS-2026-000001"); !errors.Is(err, ErrCoreUnavailable) {
		t.Fatalf("expected error for invalid idempotency key, got %v", err)
	}
}

func TestCorePermissionHolders(t *testing.T) {
	answer := `{"users": ["` + testUserB + `"]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/permission-holders" || r.Header.Get("Authorization") != "Bearer forum-secret" ||
			r.URL.RawQuery != "org="+testOrgID+"&permission=grievance.handle" {
			t.Errorf("request: %s", r.URL)
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	c := NewCore(srv.URL, "forum-secret", time.Second)
	org := testOrgID
	got, err := c.PermissionHolders(context.Background(), "grievance.handle", nil, nil, &org)
	if err != nil || len(got) != 1 || got[0] != testUserB {
		t.Fatalf("holders = %v, %v", got, err)
	}
	answer = `{"users": ["x"]}`
	if _, err := c.PermissionHolders(context.Background(), "grievance.handle", nil, nil, &org); !errors.Is(err, ErrCoreUnavailable) {
		t.Fatalf("a bad id: %v", err)
	}
}
