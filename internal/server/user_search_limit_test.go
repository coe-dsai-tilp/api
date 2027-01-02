package server

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// POST /users/search is limited per signed-in User (M23). Refused and
// not-found calls count, since guessing is the concern.
func TestUserSearchRateLimit(t *testing.T) {
	e := setup(t)
	srv := httptest.NewServer(New(Deps{Pool: e.pool, Verifier: auth.Multi{Dev: true},
		Pager: web.NewPager([]byte("k")), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		UserSearchRateLimit: 2}))
	t.Cleanup(srv.Close)
	e.srv = srv

	admin, other, nobody := e.user("admin"), e.user("other"), e.user("nobody")
	for _, u := range []string{admin, other, nobody} {
		e.onboardMemberC(u)
	}
	e.grantRole(admin, "platform_admin", "")
	e.grantRole(other, "platform_admin", "")

	search := func(token string, headers ...string) resp {
		t.Helper()
		return e.do("POST", "/users/search", token, "application/json",
			`{"email": "no-`+e.tag+`@x.test"}`, headers...)
	}
	limited := func(r resp) {
		t.Helper()
		e.expect(r, 429, "rate-limited")
		if r.header.Get("Retry-After") == "" {
			t.Fatal("no Retry-After")
		}
	}

	// Not-found calls count. A replayed Idempotency-Key counts too, and a
	// 429 is not stored under the key.
	key := "11111111-1111-4111-8111-111111111111"
	e.expect(search(admin, "Idempotency-Key", key), 404, "not-found")
	e.expect(search(admin, "Idempotency-Key", key), 404, "not-found")
	limited(search(admin))
	limited(search(admin, "Idempotency-Key", "22222222-2222-4222-8222-222222222222"))
	if n := e.scalar(`SELECT count(*)::text FROM idempotency_key WHERE user_id = $1`, e.userID(admin)); n != "1" {
		t.Fatalf("stored keys = %s, want 1", n)
	}

	// Another User has a separate count.
	e.expect(search(other), 404, "not-found")

	// Refused calls count.
	e.expect(search(nobody), 403, "forbidden")
	e.expect(search(nobody), 403, "forbidden")
	limited(search(nobody))

	// No token is 401, not a count.
	for range 3 {
		e.expect(search(""), 401, "unauthenticated")
	}
}
