package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"commons-api/internal/httpx"
	"commons-api/internal/identity"
)

const (
	testIssuer   = "https://broker.example/realms/commons"
	testAudience = "commons-api"
)

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jsonPart(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return enc(b)
}

// signToken builds a token. alg and kid go in the header; a nil key gives an
// empty signature (for alg "none").
func signToken(t *testing.T, key *rsa.PrivateKey, alg, kid string, claims map[string]any) string {
	t.Helper()
	input := jsonPart(t, map[string]string{"alg": alg, "kid": kid}) + "." + jsonPart(t, claims)
	if key == nil {
		return input + "."
	}
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + enc(sig)
}

func goodClaims(now time.Time) map[string]any {
	return map[string]any{
		"iss": testIssuer, "aud": testAudience, "sub": "user-1",
		"email": "asha@example.ac.in", "email_verified": true, "name": "Asha Rao",
		"exp": now.Add(5 * time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(),
		"auth_time": now.Add(-time.Minute).Unix(),
	}
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func jwksJSON(kid string, pub *rsa.PublicKey) []byte {
	b, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": enc(pub.N.Bytes()), "e": enc(big.NewInt(int64(pub.E)).Bytes()),
	}}})
	return b
}

func TestJWKSVerifier(t *testing.T) {
	key := newKey(t)
	other := newKey(t)

	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(jwksJSON("k1", &key.PublicKey))
	}))
	defer jwks.Close()

	v := NewJWKSVerifier(testIssuer, testAudience, jwks.URL)
	now := time.Now()

	with := func(f func(c map[string]any)) map[string]any {
		c := goodClaims(now)
		f(c)
		return c
	}

	cases := []struct {
		name  string
		token string
		ok    bool
	}{
		{"valid", signToken(t, key, "RS256", "k1", goodClaims(now)), true},
		{"wrong issuer", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { c["iss"] = "https://evil.example" })), false},
		{"wrong audience", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { c["aud"] = "other-api" })), false},
		{"audience list", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { c["aud"] = []string{"x", testAudience} })), true},
		{"expired", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { c["exp"] = now.Add(-time.Hour).Unix() })), false},
		{"no exp", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { delete(c, "exp") })), false},
		{"not yet valid", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { c["nbf"] = now.Add(time.Hour).Unix() })), false},
		{"no subject", signToken(t, key, "RS256", "k1", with(func(c map[string]any) { delete(c, "sub") })), false},
		{"alg none", signToken(t, nil, "none", "k1", goodClaims(now)), false},
		{"alg HS256", signToken(t, nil, "HS256", "k1", goodClaims(now)), false},
		{"signed by another key", signToken(t, other, "RS256", "k1", goodClaims(now)), false},
		{"unknown kid", signToken(t, key, "RS256", "nope", goodClaims(now)), false},
		{"not a jwt", "abc", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			claims, err := v.Verify(context.Background(), c.token)
			if c.ok {
				if err != nil {
					t.Fatalf("expected success: %v", err)
				}
				if claims.Subject != "user-1" || claims.Email != "asha@example.ac.in" || !claims.EmailVerified {
					t.Errorf("unexpected claims: %+v", claims)
				}
				return
			}
			if err == nil {
				t.Fatal("expected a refusal")
			}
		})
	}
}

func TestTamperedPayloadIsRefused(t *testing.T) {
	key := newKey(t)
	v := NewJWKSVerifier(testIssuer, testAudience, "")
	v.keys = map[string]*rsa.PublicKey{"k1": &key.PublicKey}
	v.fetchedAt = time.Now()

	good := signToken(t, key, "RS256", "k1", goodClaims(time.Now()))
	parts := strings.Split(good, ".")
	evil := goodClaims(time.Now())
	evil["sub"] = "admin"
	forged := parts[0] + "." + jsonPart(t, evil) + "." + parts[2]
	if _, err := v.Verify(context.Background(), forged); err == nil {
		t.Fatal("a payload changed after signing must be refused")
	}
}

func TestDevVerifier(t *testing.T) {
	c, err := DevVerifier{}.Verify(context.Background(), "dev:asha")
	if err != nil || c.Subject != "asha" || c.Email != "asha@example.ac.in" {
		t.Fatalf("got %+v, %v", c, err)
	}
	c, err = DevVerifier{}.Verify(context.Background(), "dev:bob:bob@gmail.com")
	if err != nil || c.Email != "bob@gmail.com" {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, bad := range []string{"asha", "dev:", "dev::x", ""} {
		if _, err := (DevVerifier{}).Verify(context.Background(), bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// --- middleware ---

func newStore(t *testing.T) *identity.MemStore {
	t.Helper()
	s := identity.NewMemStore(7 * 24 * time.Hour)
	identity.SeedDemoUsers(s)
	return s
}

func serve(t *testing.T, o Options, method, path, authHeader string, wrap func(http.Handler) http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	var next http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	if wrap != nil {
		next = wrap(next)
	}
	h := httpx.RequestID(Authenticate(o)(next))
	r := httptest.NewRequest(method, path, nil)
	if authHeader != "" {
		r.Header.Set("Authorization", authHeader)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func problemType(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("not a problem body: %q", w.Body.String())
	}
	s, _ := p["type"].(string)
	return strings.TrimPrefix(s, httpx.ProblemBase)
}

func TestAnonymousPassesButRequireAuthStops(t *testing.T) {
	o := Options{Verifier: DevVerifier{}, Users: newStore(t)}
	if w := serve(t, o, "GET", "/api/v1/courses", "", nil); w.Code != 200 {
		t.Errorf("anonymous public read: %d", w.Code)
	}
	w := serve(t, o, "GET", "/api/v1/users/me", "", RequireAuth)
	if w.Code != 401 || problemType(t, w) != "unauthenticated" || w.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("got %d %q %q", w.Code, problemType(t, w), w.Header().Get("WWW-Authenticate"))
	}
}

func TestBadTokenIsNeverAnonymous(t *testing.T) {
	o := Options{Verifier: DevVerifier{}, Users: newStore(t)}
	for _, h := range []string{"Bearer garbage", "Basic abc", "Bearer ", "dev:asha"} {
		w := serve(t, o, "GET", "/api/v1/courses", h, nil) // a public path
		if w.Code != 401 {
			t.Errorf("%q: status %d", h, w.Code)
		}
		if got := w.Header().Get("WWW-Authenticate"); got != `Bearer error="invalid_token"` {
			t.Errorf("%q: WWW-Authenticate = %q", h, got)
		}
	}
}

func TestUserStatusRules(t *testing.T) {
	o := Options{Verifier: DevVerifier{}, Users: newStore(t)}

	// Erased: 410 on every call, even their own profile.
	for _, path := range []string{"/api/v1/users/me", "/api/v1/runs"} {
		w := serve(t, o, "GET", path, "Bearer dev:gone", nil)
		if w.Code != 410 || problemType(t, w) != "user-erased" {
			t.Errorf("erased %s: %d %s", path, w.Code, problemType(t, w))
		}
	}
	// Suspended: only the privacy calls.
	allowed := [][2]string{
		{"GET", "/api/v1/users/me"}, {"GET", "/api/v1/users/me/notices"},
		{"POST", "/api/v1/users/me/notices/abc/read"}, {"GET", "/api/v1/users/me/consents"},
		{"POST", "/api/v1/users/me/consents"}, {"POST", "/api/v1/users/me/erasure"},
		{"GET", "/api/v1/jobs/123"},
	}
	for _, c := range allowed {
		if w := serve(t, o, c[0], c[1], "Bearer dev:sam", nil); w.Code != 200 {
			t.Errorf("suspended %s %s should pass, got %d", c[0], c[1], w.Code)
		}
	}
	blocked := [][2]string{
		{"GET", "/api/v1/runs"}, {"POST", "/api/v1/runs/a3f-0b2/enrolments"},
		{"PATCH", "/api/v1/users/me"}, {"GET", "/api/v1/users/me/enrolments"},
	}
	for _, c := range blocked {
		w := serve(t, o, c[0], c[1], "Bearer dev:sam", nil)
		if w.Code != 403 || problemType(t, w) != "user-suspended" {
			t.Errorf("suspended %s %s: %d %s", c[0], c[1], w.Code, problemType(t, w))
		}
	}
}

func TestFirstSignInEmailRules(t *testing.T) {
	o := Options{
		Verifier:     DevVerifier{},
		Users:        newStore(t),
		EmailPattern: regexp.MustCompile(`^[^@]+@example\.ac\.in$`),
	}
	// A matching email makes the User row.
	if w := serve(t, o, "GET", "/api/v1/users/me", "Bearer dev:newbie:newbie@example.ac.in", RequireAuth); w.Code != 200 {
		t.Errorf("matching email: %d", w.Code)
	}
	// A non-matching email is refused, and no row is made.
	w := serve(t, o, "GET", "/api/v1/users/me", "Bearer dev:bad:bad@gmail.com", RequireAuth)
	if w.Code != 403 || problemType(t, w) != "email-not-allowed" {
		t.Errorf("bad email: %d %s", w.Code, problemType(t, w))
	}
	if _, err := o.Users.BySubject(context.Background(), "bad"); err != identity.ErrNotFound {
		t.Errorf("no User should be made for a refused email, got %v", err)
	}
}

func TestUnverifiedEmailIsRefused(t *testing.T) {
	unverified := verifierFunc(func(context.Context, string) (*identity.Claims, error) {
		return &identity.Claims{Subject: "u9", Email: "u9@example.ac.in", EmailVerified: false}, nil
	})
	w := serve(t, Options{Verifier: unverified, Users: newStore(t)}, "GET", "/api/v1/users/me", "Bearer x", RequireAuth)
	if w.Code != 403 || problemType(t, w) != "email-not-allowed" {
		t.Errorf("got %d %s", w.Code, problemType(t, w))
	}
}

type verifierFunc func(context.Context, string) (*identity.Claims, error)

func (f verifierFunc) Verify(ctx context.Context, raw string) (*identity.Claims, error) {
	return f(ctx, raw)
}

func TestRequireOnboarded(t *testing.T) {
	o := Options{Verifier: DevVerifier{}, Users: newStore(t)}
	// asha has finished on-boarding.
	if w := serve(t, o, "GET", "/api/v1/runs", "Bearer dev:asha", RequireOnboarded); w.Code != 200 {
		t.Errorf("on-boarded: %d", w.Code)
	}
	// A new User has not.
	w := serve(t, o, "GET", "/api/v1/runs", "Bearer dev:fresh", RequireOnboarded)
	if w.Code != 403 || problemType(t, w) != "onboarding-required" {
		t.Errorf("not on-boarded: %d %s", w.Code, problemType(t, w))
	}
	// No caller at all is 401.
	if w := serve(t, o, "GET", "/api/v1/runs", "", RequireOnboarded); w.Code != 401 {
		t.Errorf("anonymous: %d", w.Code)
	}
}

func TestRequireRecentAuth(t *testing.T) {
	fresh := verifierFunc(func(context.Context, string) (*identity.Claims, error) {
		return &identity.Claims{Subject: "asha", Email: "a@example.ac.in", EmailVerified: true, AuthTime: time.Now().Add(-time.Minute)}, nil
	})
	old := verifierFunc(func(context.Context, string) (*identity.Claims, error) {
		return &identity.Claims{Subject: "asha", Email: "a@example.ac.in", EmailVerified: true, AuthTime: time.Now().Add(-time.Hour)}, nil
	})
	none := verifierFunc(func(context.Context, string) (*identity.Claims, error) {
		return &identity.Claims{Subject: "asha", Email: "a@example.ac.in", EmailVerified: true}, nil
	})
	wrap := RequireRecentAuth(300 * time.Second)

	if w := serve(t, Options{Verifier: fresh, Users: newStore(t)}, "POST", "/api/v1/users/me/erasure", "Bearer x", wrap); w.Code != 200 {
		t.Errorf("recent sign-in: %d", w.Code)
	}
	for name, v := range map[string]Verifier{"old": old, "missing auth_time": none} {
		w := serve(t, Options{Verifier: v, Users: newStore(t)}, "POST", "/api/v1/users/me/erasure", "Bearer x", wrap)
		want := `Bearer error="insufficient_user_authentication", max_age=300`
		if w.Code != 401 || problemType(t, w) != "reauthentication-required" || w.Header().Get("WWW-Authenticate") != want {
			t.Errorf("%s: %d %s %q", name, w.Code, problemType(t, w), w.Header().Get("WWW-Authenticate"))
		}
	}
}

func TestVerifierInfrastructureErrorIsA500(t *testing.T) {
	broken := verifierFunc(func(context.Context, string) (*identity.Claims, error) {
		return nil, context.DeadlineExceeded // not ErrInvalidToken
	})
	w := serve(t, Options{Verifier: broken, Users: newStore(t)}, "GET", "/api/v1/users/me", "Bearer x", nil)
	if w.Code != 500 || problemType(t, w) != "internal" {
		t.Errorf("got %d %s", w.Code, problemType(t, w))
	}
}
