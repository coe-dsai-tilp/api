package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Principal is the signed-in caller.
type Principal struct {
	User   *identity.User
	Claims *Claims
}

type ctxKey struct{}

// Caller returns the signed-in caller, or nil for an anonymous call.
func Caller(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// WithCaller puts a caller in the context, and their User id for the
// database (db.WithUser), so queries made with this context pass rbac's RLS.
func WithCaller(ctx context.Context, p *Principal) context.Context {
	if p != nil && p.User != nil {
		ctx = db.WithUser(ctx, p.User.ID)
	}
	return context.WithValue(ctx, ctxKey{}, p)
}

// Policy is what a route demands of its caller (api.md section 2).
type Policy struct {
	// Public routes take anonymous calls. A token, if sent, is still checked:
	// a bad token is never treated as anonymous.
	Public bool
	// AllowSuspended lets a suspended or erasure_pending User through. Only
	// for their privacy calls: GET /users/me, notices, consents, erasure.
	AllowSuspended bool
	// Onboarded demands finished on-boarding. Until then a User may call
	// only /users/me..., their own Jobs and public reads.
	Onboarded bool
}

// Common policies.
var (
	PublicRead  = Policy{Public: true}
	PrivacyCall = Policy{AllowSuspended: true}
	SignedIn    = Policy{}
	Onboarded   = Policy{Onboarded: true}
)

// Authenticator resolves the caller.
type Authenticator struct {
	Verifier Verifier
	Pool     *pgxpool.Pool
	Log      *slog.Logger
}

func unauthenticated(detail string, tokenSent bool) *web.Error {
	p := web.Problem(web.Unauthenticated, detail)
	if tokenSent {
		p.Header("WWW-Authenticate", `Bearer error="invalid_token"`)
	}
	return p
}

// resolve runs the per-call steps of api.md section 2, Tokens:
//  1. verify the token;
//  2. find the User by sub, or create them at first sign-in (flow 1);
//  3. refuse an erased User with 410 on every call.
//
// Suspension and on-boarding depend on the route, so Guard checks them.
func (a *Authenticator) resolve(r *http.Request) (*Principal, error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return nil, nil
	}
	scheme, token, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return nil, unauthenticated("Send Authorization: Bearer <token>.", true)
	}
	claims, err := a.Verifier.Verify(r.Context(), strings.TrimSpace(token))
	if err != nil {
		if errors.Is(err, ErrInvalidToken) {
			a.Log.InfoContext(r.Context(), "token refused", "request_id", web.RequestID(r.Context()), "reason", err)
			return nil, unauthenticated("The token is invalid or expired.", true)
		}
		return nil, err // the broker's keys could not be fetched: 500
	}

	// One call finds the User or makes them. rbac's RLS hides app_user until
	// commons.user_id is set, so the API cannot look the User up itself.
	u, err := identity.ResolveAtSignIn(r.Context(), a.Pool, identity.NewUser{
		Subject:     claims.Subject,
		Email:       claims.Email,
		DisplayName: identity.SuggestDisplayName(claims.GivenName, claims.Name, nil),
	})
	if db.NotFound(err) {
		// A new User needs an email (data model). Its pattern and
		// verification are checked at on-boarding (flow 1, step 4).
		return nil, web.Problem(web.EmailNotAllowed, "The identity provider sent no email address.")
	}
	if err != nil {
		return nil, err
	}
	if u.Status == identity.Erased {
		return nil, web.Problem(web.UserErased, "This account was erased.")
	}
	return &Principal{User: u, Claims: claims}, nil
}

// Guard wraps a handler with the caller checks of its policy.
func (a *Authenticator) Guard(p Policy, next web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		caller, err := a.resolve(r)
		if err != nil {
			return err
		}
		if caller == nil {
			if p.Public {
				return next(w, r)
			}
			return unauthenticated("Sign in to use this call.", false)
		}

		switch caller.User.Status {
		case identity.Suspended, identity.ErasurePending:
			if !p.AllowSuspended {
				return web.Problem(web.UserSuspended, "The account is suspended.")
			}
		}
		if p.Onboarded && !caller.User.Onboarded() {
			return web.Problem(web.OnboardingRequired, "Finish on-boarding first: POST /api/v1/users/me/onboarding.")
		}
		return next(w, r.WithContext(WithCaller(r.Context(), caller)))
	}
}
