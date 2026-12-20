package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"commons-api/internal/httpx"
	"commons-api/internal/identity"
)

// Principal is the signed-in caller of one request.
type Principal struct {
	Claims *identity.Claims
	User   *identity.User
}

type ctxKey struct{}

// FromContext returns the caller. ok is false for an anonymous request.
func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(*Principal)
	return p, ok
}

// Options are the dependencies of Authenticate.
type Options struct {
	Verifier Verifier
	Users    identity.Store
	// EmailPattern is the platform setting email_pattern. Nil means any email.
	EmailPattern *regexp.Regexp
	Logger       *slog.Logger
}

// Authenticate runs the per-call steps of api.md section 2:
//
//  1. No Authorization header: the request is anonymous. A route that needs a
//     caller wraps itself in RequireAuth. A bad token is never treated as
//     anonymous: it gets 401.
//  2. Verify the token, then look up the User by subject (first sign-in makes
//     the row, after the email checks).
//  3. An erased User gets 410 on every call. A suspended or erasure_pending
//     User gets 403 user-suspended, except on their privacy calls.
func Authenticate(o Options) func(http.Handler) http.Handler {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := r.Header.Get("Authorization")
			if header == "" {
				next.ServeHTTP(w, r)
				return
			}
			scheme, token, ok := strings.Cut(header, " ")
			token = strings.TrimSpace(token)
			if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
				rejectToken(w, r, "The Authorization header must be: Bearer <access token>.")
				return
			}
			claims, err := o.Verifier.Verify(r.Context(), token)
			if err != nil {
				if errors.Is(err, ErrInvalidToken) {
					log.Info("token refused", "reason", err.Error(), "request_id", httpx.RequestIDFrom(r.Context()))
					rejectToken(w, r, "The access token is invalid or expired.")
					return
				}
				log.Error("token check failed", "err", err, "request_id", httpx.RequestIDFrom(r.Context()))
				httpx.WriteProblem(w, r, httpx.Internal, "", nil)
				return
			}
			user, err := o.Users.BySubject(r.Context(), claims.Subject)
			if errors.Is(err, identity.ErrNotFound) {
				if !claims.EmailVerified || (o.EmailPattern != nil && !o.EmailPattern.MatchString(claims.Email)) {
					httpx.WriteProblem(w, r, httpx.EmailNotAllowed,
						"The email is not verified, or does not match the allowed pattern.", nil)
					return
				}
				user, err = o.Users.Create(r.Context(), claims)
			}
			if err != nil {
				log.Error("user lookup failed", "err", err, "request_id", httpx.RequestIDFrom(r.Context()))
				httpx.WriteProblem(w, r, httpx.Internal, "", nil)
				return
			}
			switch user.Status {
			case identity.Erased:
				httpx.WriteProblem(w, r, httpx.UserErased, "This User was erased.", nil)
				return
			case identity.Suspended, identity.ErasurePending:
				if !privacyCall(r.Method, r.URL.Path) {
					httpx.WriteProblem(w, r, httpx.UserSuspended, "This User is suspended.", nil)
					return
				}
			}
			ctx := context.WithValue(r.Context(), ctxKey{}, &Principal{Claims: claims, User: user})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func rejectToken(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	httpx.WriteProblem(w, r, httpx.Unauthenticated, detail, nil)
}

// privacyCall lists what a suspended or erasure_pending User may still do
// (api.md section 2, step 3): their own profile, notices, consents, the erasure
// request and the Job it starts. The handler of GET /jobs/{id} must still check
// that the Job is the caller's own erasure Job.
func privacyCall(method, path string) bool {
	p := strings.TrimPrefix(path, "/api/v1")
	get := method == http.MethodGet
	post := method == http.MethodPost
	switch {
	case get && p == "/users/me":
		return true
	case get && p == "/users/me/notices":
		return true
	case post && strings.HasPrefix(p, "/users/me/notices/") && strings.HasSuffix(p, "/read"):
		return true
	case (get || post) && p == "/users/me/consents":
		return true
	case post && p == "/users/me/erasure":
		return true
	case get && strings.HasPrefix(p, "/jobs/"):
		return true
	}
	return false
}

// RequireAuth answers 401 unauthenticated when there is no signed-in caller.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := FromContext(r.Context()); !ok {
			httpx.WriteProblem(w, r, httpx.Unauthenticated, "Sign in to call this endpoint.", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireOnboarded answers 403 onboarding-required until the caller has
// finished on-boarding. Until then a signed-in User may call only the
// /users/me endpoints, GET /jobs/{id} for their own Jobs, and public reads
// (api.md section 2, On-boarding gate). Wrap every other protected route.
func RequireOnboarded(next http.Handler) http.Handler {
	return RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := FromContext(r.Context())
		if !p.User.OnboardingFinished() {
			httpx.WriteProblem(w, r, httpx.OnboardingRequired, "Finish on-boarding first.", nil)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// RequireRecentAuth is for calls that need a recent sign-in, such as erasure
// (300 seconds) or unbounded queries. It checks the token's auth_time and
// answers 401 reauthentication-required with the RFC 9470 header.
func RequireRecentAuth(maxAge time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := FromContext(r.Context())
			at := p.Claims.AuthTime
			if at.IsZero() || time.Since(at) > maxAge {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer error="insufficient_user_authentication", max_age=%d`, int(maxAge.Seconds())))
				httpx.WriteProblem(w, r, httpx.ReauthenticationRequired,
					"Sign in again to continue.", nil)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}
