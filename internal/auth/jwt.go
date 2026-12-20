// Package auth checks bearer tokens and applies the per-call User rules of
// api.md section 2. It uses only the standard library.
package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"commons-api/internal/identity"
)

// ErrInvalidToken means the token is missing a valid signature or fails a claim
// check. The client gets 401 and never learns which check failed.
var ErrInvalidToken = errors.New("invalid token")

// Verifier turns a raw bearer token into claims.
type Verifier interface {
	Verify(ctx context.Context, rawToken string) (*identity.Claims, error)
}

// minRefetch limits how often an unknown key id can trigger a JWKS download.
const minRefetch = 30 * time.Second

// JWKSVerifier verifies RS256 access tokens from one issuer (the identity
// broker), using the issuer's keys from a JWKS URL. Issuer and audience come
// from deployment configuration (api.md section 2).
type JWKSVerifier struct {
	Issuer   string
	Audience string
	JWKSURL  string
	Client   *http.Client
	Leeway   time.Duration // clock skew allowed on exp and nbf
	KeyTTL   time.Duration // how long downloaded keys are trusted

	mu        sync.Mutex // also held during a download: simple, fine for a scaffold
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
	now       func() time.Time
}

// NewJWKSVerifier makes a verifier with sensible defaults.
func NewJWKSVerifier(issuer, audience, jwksURL string) *JWKSVerifier {
	return &JWKSVerifier{
		Issuer:   issuer,
		Audience: audience,
		JWKSURL:  jwksURL,
		Client:   &http.Client{Timeout: 5 * time.Second},
		Leeway:   30 * time.Second,
		KeyTTL:   10 * time.Minute,
		now:      time.Now,
	}
}

type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

type rawClaims struct {
	Iss           string   `json:"iss"`
	Aud           audience `json:"aud"`
	Exp           float64  `json:"exp"`
	Nbf           float64  `json:"nbf"`
	Sub           string   `json:"sub"`
	Email         string   `json:"email"`
	EmailVerified bool     `json:"email_verified"`
	Name          string   `json:"name"`
	GivenName     string   `json:"given_name"`
	AuthTime      float64  `json:"auth_time"`
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, a...))
}

// Verify checks the signature (RS256 only), then iss, aud, exp, nbf and sub.
func (v *JWKSVerifier) Verify(ctx context.Context, raw string) (*identity.Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, invalid("not a JWT")
	}
	hb, err := b64(parts[0])
	if err != nil {
		return nil, invalid("bad header encoding")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &header); err != nil {
		return nil, invalid("bad header")
	}
	if header.Alg != "RS256" { // rejects "none" and HMAC tricks
		return nil, invalid("alg %q not accepted", header.Alg)
	}
	sig, err := b64(parts[2])
	if err != nil {
		return nil, invalid("bad signature encoding")
	}
	key, err := v.keyFor(ctx, header.Kid)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil {
		return nil, invalid("signature does not match")
	}
	cb, err := b64(parts[1])
	if err != nil {
		return nil, invalid("bad payload encoding")
	}
	var rc rawClaims
	if err := json.Unmarshal(cb, &rc); err != nil {
		return nil, invalid("bad payload")
	}
	return v.check(rc)
}

func (v *JWKSVerifier) check(rc rawClaims) (*identity.Claims, error) {
	now := v.now()
	if rc.Iss != v.Issuer {
		return nil, invalid("issuer")
	}
	okAud := false
	for _, a := range rc.Aud {
		if a == v.Audience {
			okAud = true
		}
	}
	if !okAud {
		return nil, invalid("audience")
	}
	if rc.Exp == 0 || now.After(time.Unix(int64(rc.Exp), 0).Add(v.Leeway)) {
		return nil, invalid("expired")
	}
	if rc.Nbf != 0 && now.Before(time.Unix(int64(rc.Nbf), 0).Add(-v.Leeway)) {
		return nil, invalid("not yet valid")
	}
	if rc.Sub == "" {
		return nil, invalid("no subject")
	}
	c := &identity.Claims{
		Subject:       rc.Sub,
		Email:         rc.Email,
		EmailVerified: rc.EmailVerified,
		Name:          rc.Name,
		GivenName:     rc.GivenName,
	}
	if rc.AuthTime != 0 {
		c.AuthTime = time.Unix(int64(rc.AuthTime), 0)
	}
	return c, nil
}

func (v *JWKSVerifier) keyFor(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if k, ok := v.keys[kid]; ok && now.Sub(v.fetchedAt) < v.KeyTTL {
		return k, nil
	}
	if v.keys == nil || now.Sub(v.fetchedAt) >= minRefetch {
		if err := v.fetch(ctx); err != nil {
			return nil, fmt.Errorf("fetch signing keys: %w", err) // not ErrInvalidToken: a 500
		}
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	return nil, invalid("unknown key id")
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (v *JWKSVerifier) fetch(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks: status %d", resp.StatusCode)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Use == "enc" {
			continue
		}
		pub, err := parseRSAKey(k)
		if err != nil {
			continue
		}
		keys[k.Kid] = pub
	}
	v.keys = keys
	v.fetchedAt = v.now()
	return nil
}

func parseRSAKey(k jwk) (*rsa.PublicKey, error) {
	nb, err := b64(k.N)
	if err != nil {
		return nil, err
	}
	eb, err := b64(k.E)
	if err != nil {
		return nil, err
	}
	e := new(big.Int).SetBytes(eb)
	if !e.IsInt64() || e.Int64() > 1<<31-1 {
		return nil, errors.New("exponent too large")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(e.Int64())}, nil
}

// DevVerifier accepts tokens of the form dev:<sub> or dev:<sub>:<email>, with
// no signature. It exists only for local demos and must never run in a
// deployment; main refuses to start it unless DEV_AUTH=1.
type DevVerifier struct{}

func (DevVerifier) Verify(_ context.Context, raw string) (*identity.Claims, error) {
	rest, ok := strings.CutPrefix(raw, "dev:")
	if !ok || rest == "" {
		return nil, invalid("not a dev token")
	}
	sub, email, hasEmail := strings.Cut(rest, ":")
	if sub == "" {
		return nil, invalid("not a dev token")
	}
	if !hasEmail || email == "" {
		email = sub + "@example.ac.in"
	}
	return &identity.Claims{Subject: sub, Email: email, EmailVerified: true, Name: sub, AuthTime: time.Now()}, nil
}
