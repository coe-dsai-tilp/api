// Package reauth enforces a recent sign-in (commons docs/api.md section 5.1,
// POST /users/me/erasure; section 1, Unbounded queries). The rule is
// checked in the API against the token's auth_time claim from the broker
// _(decided in review)_.
package reauth

import (
	"net/http"
	"strconv"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Default is the window for erasure and identity correction: 300 seconds
// _(assumed)_.
const Default = 300 * time.Second

// Check returns 401 reauthentication-required unless the caller signed in
// within maxAge. A token without auth_time counts as too old. The
// WWW-Authenticate header follows RFC 9470, so the client can send the
// user back to the issuer with max_age and retry.
func Check(r *http.Request, maxAge time.Duration) error {
	return CheckAt(r, maxAge, time.Now())
}

// CheckAt is Check at a given time. For tests.
func CheckAt(r *http.Request, maxAge time.Duration, now time.Time) error {
	c := auth.Caller(r.Context())
	if c != nil && c.Claims != nil && !c.Claims.AuthTime.IsZero() && now.Sub(c.Claims.AuthTime) <= maxAge {
		return nil
	}
	secs := strconv.Itoa(int(maxAge / time.Second))
	return web.Problem(web.ReauthenticationNeeded, "Sign in again, then retry within "+secs+" seconds.").
		Header("WWW-Authenticate", `Bearer error="insufficient_user_authentication", max_age=`+secs).
		With("max_age", int(maxAge/time.Second))
}
