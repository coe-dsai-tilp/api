// Package service checks the credentials of other services calling Core's
// internal API (commons docs/api-internal.md section 2): one credential per
// calling service, and an allow-list per call.
package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// Known service names _(assumed)_.
const (
	Forum   = "forum"
	Content = "content"
	// Search is the indexer of the search repository. The search service
	// itself calls Core with the User's own token, never with this.
	Search = "search"
)

// Credentials maps a service name to its token.
type Credentials map[string]string

// Parse reads SERVICE_TOKENS: name=token pairs separated by commas, for
// example "forum=...,content=...,search=...". Each token is at least 32 characters.
func Parse(s string) (Credentials, error) {
	c := Credentials{}
	if strings.TrimSpace(s) == "" {
		return c, nil
	}
	for _, pair := range strings.Split(s, ",") {
		name, tok, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || name == "" {
			return nil, errors.New("SERVICE_TOKENS: use name=token pairs separated by commas")
		}
		if len(tok) < 32 {
			return nil, fmt.Errorf("SERVICE_TOKENS: the token of %s must be at least 32 characters", name)
		}
		if _, dup := c[name]; dup {
			return nil, fmt.Errorf("SERVICE_TOKENS: %s is given twice", name)
		}
		c[name] = tok
	}
	return c, nil
}

// identify returns the service whose token the request carries, or "".
// Every token is compared, so the time taken does not tell which matched.
func (c Credentials) identify(r *http.Request) string {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	tok = strings.TrimSpace(tok)
	found := ""
	for name, want := range c {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(want)) == 1 {
			found = name
		}
	}
	return found
}

type ctxKey struct{}

// Name returns the calling service, or "" for a call that is not from one.
func Name(ctx context.Context) string {
	s, _ := ctx.Value(ctxKey{}).(string)
	return s
}

// FromRequest identifies a service credential on a call that also serves
// signed-in Users, such as POST /users/lookup. "" if it is not one.
func (c Credentials) FromRequest(r *http.Request) string { return c.identify(r) }

// Guard lets through only the listed services.
func (c Credentials) Guard(allowed []string, next web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		name := c.identify(r)
		if name == "" {
			return web.Problem(web.Unauthenticated, "A service credential is required.")
		}
		for _, a := range allowed {
			if a == name {
				return next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, name)))
			}
		}
		return web.Problem(web.Forbidden, "This service may not make this call.")
	}
}
