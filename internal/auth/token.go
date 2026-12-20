// Package auth checks the caller's token and resolves the User
// (commons docs/api.md section 2, Tokens; flow 1).
//
// The API never issues tokens. The identity broker (Keycloak, planned) signs
// them; the API only verifies them with the broker's public keys.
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
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Claims are the token claims the API reads.
type Claims struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	GivenName     string
	// ClientID is the client the token was issued to (azp). Consent rows
	// record their source from it _(assumed)_.
	ClientID string
	// AuthTime is when the user last signed in at the broker; zero if the
	// token has no auth_time.
	AuthTime time.Time
}

// ErrInvalidToken covers every reason to refuse a token. The reason is
// logged, never sent to the client.
var ErrInvalidToken = errors.New("invalid token")

// Verifier checks a bearer token.
type Verifier interface {
	Verify(ctx context.Context, token string) (*Claims, error)
}

// Leeway allows for clock skew between the broker and the API.
const Leeway = 60 * time.Second

// OIDC verifies RS256 JWT access tokens from one issuer (api.md: the API
// trusts one issuer, the identity broker).
type OIDC struct {
	Issuer   string
	Audience string
	JWKSURL  string
	Client   *http.Client
	Now      func() time.Time

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
}

// keyTTL is how long fetched keys are trusted before a refresh; minRefetch
// stops an attacker forcing a fetch per request with unknown key ids.
const (
	keyTTL     = time.Hour
	minRefetch = time.Minute
)

func (o *OIDC) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Iss           string          `json:"iss"`
	Sub           string          `json:"sub"`
	Aud           json.RawMessage `json:"aud"`
	Exp           *float64        `json:"exp"`
	Nbf           *float64        `json:"nbf"`
	AuthTime      *float64        `json:"auth_time"`
	Azp           string          `json:"azp"`
	Email         string          `json:"email"`
	EmailVerified bool            `json:"email_verified"`
	Name          string          `json:"name"`
	GivenName     string          `json:"given_name"`
}

func unix(f float64) time.Time { return time.Unix(int64(f), 0) }

// Verify checks the signature, iss, aud, exp and nbf.
func (o *OIDC) Verify(ctx context.Context, token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: not a JWT", ErrInvalidToken)
	}
	var h jwtHeader
	if err := decodeSegment(parts[0], &h); err != nil {
		return nil, fmt.Errorf("%w: header: %v", ErrInvalidToken, err)
	}
	// Only RS256. This refuses "none" and the HS256 key-confusion attack.
	if h.Alg != "RS256" {
		return nil, fmt.Errorf("%w: alg %q not allowed", ErrInvalidToken, h.Alg)
	}
	key, err := o.key(ctx, h.Kid)
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: signature encoding", ErrInvalidToken)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig); err != nil {
		return nil, fmt.Errorf("%w: bad signature", ErrInvalidToken)
	}

	var c jwtClaims
	if err := decodeSegment(parts[1], &c); err != nil {
		return nil, fmt.Errorf("%w: claims: %v", ErrInvalidToken, err)
	}
	now := o.now()
	switch {
	case c.Iss != o.Issuer:
		return nil, fmt.Errorf("%w: issuer %q", ErrInvalidToken, c.Iss)
	case !audienceHas(c.Aud, o.Audience):
		return nil, fmt.Errorf("%w: audience", ErrInvalidToken)
	case c.Exp == nil:
		return nil, fmt.Errorf("%w: no exp", ErrInvalidToken)
	case now.After(unix(*c.Exp).Add(Leeway)):
		return nil, fmt.Errorf("%w: expired", ErrInvalidToken)
	case c.Nbf != nil && now.Add(Leeway).Before(unix(*c.Nbf)):
		return nil, fmt.Errorf("%w: not yet valid", ErrInvalidToken)
	case c.Sub == "":
		return nil, fmt.Errorf("%w: no sub", ErrInvalidToken)
	}

	out := &Claims{
		Subject:       c.Sub,
		Email:         c.Email,
		EmailVerified: c.EmailVerified,
		Name:          c.Name,
		GivenName:     c.GivenName,
		ClientID:      c.Azp,
	}
	if c.AuthTime != nil {
		out.AuthTime = unix(*c.AuthTime)
	}
	return out, nil
}

func decodeSegment(seg string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func audienceHas(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return slices.Contains(many, want)
	}
	return false
}

// key returns the public key for kid, fetching the key set when it is stale
// or the kid is unknown (the broker rotated its keys).
func (o *OIDC) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if k, ok := o.keys[kid]; ok && o.now().Sub(o.fetchedAt) < keyTTL {
		return k, nil
	}
	if o.now().Sub(o.fetchedAt) >= minRefetch || o.keys == nil {
		keys, err := o.fetch(ctx)
		if err != nil {
			// Keep serving with the keys we have if the broker is briefly down.
			if k, ok := o.keys[kid]; ok {
				return k, nil
			}
			return nil, fmt.Errorf("fetch signing keys: %w", err)
		}
		o.keys, o.fetchedAt = keys, o.now()
	}
	if k, ok := o.keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w: unknown key id %q", ErrInvalidToken, kid)
}

type jwks struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (o *OIDC) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.JWKSURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS status %d", resp.StatusCode)
	}
	var set jwks
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return nil, err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return nil, errors.New("JWKS holds no RSA signing keys")
	}
	return keys, nil
}

// Dev accepts unsigned tokens "dev:<name>" for local demos without a broker.
// "dev:<name>:unverified" gives a token whose email is not verified.
//
// Never enable it in a deployment: anyone could claim any identity.
type Dev struct{}

var devToken = regexp.MustCompile(`^dev:([a-z][a-z0-9_]{0,31})(:unverified)?$`)

// IsDevToken reports whether the token has the dev form.
func IsDevToken(token string) bool { return strings.HasPrefix(token, "dev:") }

func (Dev) Verify(_ context.Context, token string) (*Claims, error) {
	m := devToken.FindStringSubmatch(token)
	if m == nil {
		return nil, fmt.Errorf("%w: dev tokens look like dev:asha", ErrInvalidToken)
	}
	name := strings.ToUpper(m[1][:1]) + m[1][1:]
	return &Claims{
		Subject:       "dev|" + m[1],
		Email:         m[1] + "@example.ac.in",
		EmailVerified: m[2] == "",
		Name:          name + " Tester",
		GivenName:     name,
		ClientID:      "dev",
		AuthTime:      time.Now(),
	}, nil
}

// Multi sends dev tokens to Dev (when enabled) and the rest to OIDC (when
// configured).
type Multi struct {
	OIDC *OIDC
	Dev  bool
}

func (m Multi) Verify(ctx context.Context, token string) (*Claims, error) {
	if m.Dev && IsDevToken(token) {
		return Dev{}.Verify(ctx, token)
	}
	if m.OIDC == nil {
		return nil, fmt.Errorf("%w: no issuer is configured", ErrInvalidToken)
	}
	return m.OIDC.Verify(ctx, token)
}
