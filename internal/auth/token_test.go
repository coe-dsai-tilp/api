package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type testIssuer struct {
	key   *rsa.PrivateKey
	kid   string
	srv   *httptest.Server
	hits  int
	oidc  *OIDC
	clock time.Time
}

func newIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ti := &testIssuer{key: key, kid: "k1", clock: time.Now()}
	ti.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ti.hits++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": ti.kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(ti.srv.Close)
	ti.oidc = &OIDC{
		Issuer: "https://broker.test/realms/commons", Audience: "commons-api",
		JWKSURL: ti.srv.URL, Now: func() time.Time { return ti.clock },
	}
	return ti
}

func seg(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (ti *testIssuer) sign(header, claims map[string]any) string {
	signing := seg(header) + "." + seg(claims)
	d := sha256.Sum256([]byte(signing))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, ti.key, crypto.SHA256, d[:])
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (ti *testIssuer) claims() map[string]any {
	return map[string]any{
		"iss": "https://broker.test/realms/commons", "aud": []string{"commons-api", "account"},
		"sub": "abc-123", "exp": ti.clock.Add(5 * time.Minute).Unix(),
		"email": "asha@example.ac.in", "email_verified": true,
		"name": "Asha Rao", "given_name": "Asha", "azp": "web",
		"auth_time": ti.clock.Add(-time.Minute).Unix(),
	}
}

func (ti *testIssuer) header() map[string]any {
	return map[string]any{"alg": "RS256", "kid": ti.kid, "typ": "JWT"}
}

func TestValidToken(t *testing.T) {
	ti := newIssuer(t)
	c, err := ti.oidc.Verify(context.Background(), ti.sign(ti.header(), ti.claims()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "abc-123" || c.Email != "asha@example.ac.in" || !c.EmailVerified ||
		c.GivenName != "Asha" || c.ClientID != "web" || c.AuthTime.IsZero() {
		t.Fatalf("claims = %+v", c)
	}
}

func TestRefusedTokens(t *testing.T) {
	ti := newIssuer(t)
	mod := func(f func(h, c map[string]any)) string {
		h, c := ti.header(), ti.claims()
		f(h, c)
		return ti.sign(h, c)
	}
	valid := ti.sign(ti.header(), ti.claims())
	parts := strings.Split(valid, ".")

	cases := map[string]string{
		"alg none":       seg(map[string]any{"alg": "none"}) + "." + parts[1] + ".",
		"alg HS256":      mod(func(h, c map[string]any) { h["alg"] = "HS256" }),
		"wrong issuer":   mod(func(h, c map[string]any) { c["iss"] = "https://evil.test" }),
		"wrong audience": mod(func(h, c map[string]any) { c["aud"] = "other-api" }),
		"expired":        mod(func(h, c map[string]any) { c["exp"] = ti.clock.Add(-2 * time.Minute).Unix() }),
		"no exp":         mod(func(h, c map[string]any) { delete(c, "exp") }),
		"not yet valid":  mod(func(h, c map[string]any) { c["nbf"] = ti.clock.Add(5 * time.Minute).Unix() }),
		"no sub":         mod(func(h, c map[string]any) { c["sub"] = "" }),
		"unknown kid":    mod(func(h, c map[string]any) { h["kid"] = "other" }),
		"changed claims": parts[0] + "." + seg(map[string]any{"sub": "admin"}) + "." + parts[2],
		"not a JWT":      "abc",
	}
	for name, tok := range cases {
		if _, err := ti.oidc.Verify(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}

func TestClockLeeway(t *testing.T) {
	ti := newIssuer(t)
	c := ti.claims()
	c["exp"] = ti.clock.Add(-30 * time.Second).Unix() // inside the 60 s leeway
	if _, err := ti.oidc.Verify(context.Background(), ti.sign(ti.header(), c)); err != nil {
		t.Fatalf("token inside leeway refused: %v", err)
	}
}

func TestKeysAreCached(t *testing.T) {
	ti := newIssuer(t)
	tok := ti.sign(ti.header(), ti.claims())
	for range 5 {
		if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
			t.Fatal(err)
		}
	}
	if ti.hits != 1 {
		t.Fatalf("JWKS fetched %d times, want 1", ti.hits)
	}
	// Unknown key ids must not trigger a fetch per request.
	h := ti.header()
	h["kid"] = "unknown"
	for range 5 {
		_, _ = ti.oidc.Verify(context.Background(), ti.sign(h, ti.claims()))
	}
	if ti.hits != 1 {
		t.Fatalf("JWKS fetched %d times after unknown kids, want 1", ti.hits)
	}
}

func TestDevTokens(t *testing.T) {
	m := Multi{Dev: true}
	c, err := m.Verify(context.Background(), "dev:asha")
	if err != nil || c.Subject != "dev|asha" || !c.EmailVerified {
		t.Fatalf("dev:asha: %+v %v", c, err)
	}
	c, err = m.Verify(context.Background(), "dev:ravi:unverified")
	if err != nil || c.EmailVerified {
		t.Fatalf("unverified: %+v %v", c, err)
	}
	if _, err := m.Verify(context.Background(), "dev:Bad Name"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("bad dev token: %v", err)
	}
	// Disabled dev mode refuses dev tokens.
	if _, err := (Multi{}).Verify(context.Background(), "dev:asha"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("dev token with dev mode off: %v", err)
	}
}
