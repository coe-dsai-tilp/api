// Package reauth checks the recent-authentication rule (api.md section 5.1).
package reauth

import (
	"context"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

const MaxAge = 300 * time.Second

// Check returns reauthentication-required when the token has no auth_time or
// the last sign-in is older than five minutes.
func Check(ctx context.Context) error {
	p := auth.Caller(ctx)
	if p == nil || p.Claims == nil || p.Claims.AuthTime.IsZero() {
		return required()
	}
	now := time.Now()
	if p.Claims.AuthTime.After(now.Add(time.Minute)) || now.Sub(p.Claims.AuthTime) > MaxAge {
		return required()
	}
	return nil
}

func required() error {
	return web.Problem(web.ReauthenticationNeeded, "Sign in again to continue.").Header("WWW-Authenticate", `Bearer error="insufficient_user_authentication", max_age=300`)
}
