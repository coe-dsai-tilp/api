package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"commons-api/internal/auth"
	"commons-api/internal/httpx"
	"commons-api/internal/identity"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	store := identity.NewMemStore(7 * 24 * time.Hour)
	identity.SeedDemoUsers(store)
	h := New(server_deps(store))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func server_deps(store identity.Store) Deps {
	return Deps{
		Verifier:     auth.DevVerifier{},
		Users:        store,
		EmailPattern: regexp.MustCompile(`^[^@]+@example\.ac\.in$`),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func get(t *testing.T, srv *httptest.Server, path, token string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func TestHealthz(t *testing.T) {
	srv := newTestServer(t)
	resp, body := get(t, srv, "/healthz", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Request-Id") == "" {
		t.Error("every response carries X-Request-Id")
	}
}

func TestGetMe(t *testing.T) {
	srv := newTestServer(t)
	resp, body := get(t, srv, "/api/v1/users/me", "dev:asha")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") == "" {
		t.Error("GET /users/me must return a strong ETag")
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type %q", ct)
	}

	var me map[string]any
	if err := json.Unmarshal(body, &me); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "legal_name", "display_name", "date_of_birth", "is_minor", "email",
		"apaar_abc_id", "apaar_locks_at", "status", "onboarding", "grants", "notices", "meta", "created_at", "updated_at"} {
		if _, ok := me[field]; !ok {
			t.Errorf("missing field %q", field)
		}
	}
	if me["display_name"] != "Amazing Asha" || me["status"] != "active" {
		t.Errorf("unexpected values: %v", me)
	}
	ob := me["onboarding"].(map[string]any)
	if ob["finished"] != true {
		t.Errorf("onboarding: %v", ob)
	}
	// Every timestamp prints in IST, never Z.
	for _, k := range []string{"created_at", "updated_at"} {
		if s, _ := me[k].(string); !strings.HasSuffix(s, "+05:30") {
			t.Errorf("%s = %q, want an IST offset", k, s)
		}
	}
	if s, _ := ob["finished_at"].(string); !strings.HasSuffix(s, "+05:30") {
		t.Errorf("finished_at = %q", s)
	}
	// Lists are [] and not null.
	if g, ok := me["grants"].([]any); !ok || len(g) != 0 {
		t.Errorf("grants = %v", me["grants"])
	}
}

func TestGetMeFirstSignInMakesAUser(t *testing.T) {
	srv := newTestServer(t)
	_, first := get(t, srv, "/api/v1/users/me", "dev:newbie:newbie@example.ac.in")
	_, again := get(t, srv, "/api/v1/users/me", "dev:newbie:newbie@example.ac.in")

	var a, b map[string]any
	_ = json.Unmarshal(first, &a)
	_ = json.Unmarshal(again, &b)
	if a["id"] == nil || a["id"] != b["id"] {
		t.Fatalf("the same subject must map to the same User: %v vs %v", a["id"], b["id"])
	}
	if ob := a["onboarding"].(map[string]any); ob["finished"] != false {
		t.Errorf("a new User has not finished on-boarding: %v", ob)
	}
	if name, _ := a["display_name"].(string); name == "" {
		t.Error("display_name is mandatory and gets a friendly default")
	}
}

func TestGetMeErrors(t *testing.T) {
	srv := newTestServer(t)
	cases := []struct {
		name, token string
		status      int
		problem     string
	}{
		{"no token", "", 401, "unauthenticated"},
		{"bad token", "garbage", 401, "unauthenticated"},
		{"erased", "dev:gone", 410, "user-erased"},
		{"email not allowed", "dev:bad:bad@gmail.com", 403, "email-not-allowed"},
	}
	for _, c := range cases {
		resp, body := get(t, srv, "/api/v1/users/me", c.token)
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.status)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
			t.Errorf("%s: content type %q", c.name, ct)
		}
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		if p["type"] != httpx.ProblemBase+c.problem || p["request_id"] == "" {
			t.Errorf("%s: %v", c.name, p)
		}
	}
	// A suspended User may still read their own profile.
	if resp, _ := get(t, srv, "/api/v1/users/me", "dev:sam"); resp.StatusCode != 200 {
		t.Errorf("suspended User reading /users/me: %d", resp.StatusCode)
	}
}

func TestUnknownRouteIsAProblem(t *testing.T) {
	srv := newTestServer(t)
	resp, body := get(t, srv, "/api/v1/nothing", "")
	if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestRequestIDIsEchoed(t *testing.T) {
	srv := newTestServer(t)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req.Header.Set("X-Request-Id", "demo-request-001")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("X-Request-Id"); got != "demo-request-001" {
		t.Errorf("got %q", got)
	}
}
