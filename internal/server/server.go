// Package server wires routes and middleware.
package server

import (
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/enrolments"
	"github.com/coe-dsai-tilp/api/internal/users"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Deps are what the server needs.
type Deps struct {
	Pool           *pgxpool.Pool
	Verifier       auth.Verifier
	Pager          *web.Pager
	Log            *slog.Logger
	ClientIPHeader string
	PublicBaseURL  string
}

// New builds the HTTP handler.
func New(d Deps) http.Handler {
	a := &auth.Authenticator{Verifier: d.Verifier, Pool: d.Pool, Log: d.Log}
	u := &users.Handlers{Pool: d.Pool, Log: d.Log}
	c := &catalogue.Handlers{Pool: d.Pool, Pager: d.Pager, PublicBaseURL: d.PublicBaseURL}
	e := &enrolments.Handlers{Pool: d.Pool, Pager: d.Pager, Log: d.Log}

	mux := http.NewServeMux()
	route := func(pattern string, p auth.Policy, h web.HandlerFunc) {
		mux.Handle(pattern, a.Guard(p, h))
	}
	const v1 = "/api/v1"

	// Liveness. No data, no auth.
	mux.Handle("GET /healthz", web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		if err := d.Pool.Ping(r.Context()); err != nil {
			return web.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		}
		return web.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}))

	// 5.1 Identity. GET /users/me is a privacy call: suspended Users keep it.
	route("GET "+v1+"/users/me", auth.PrivacyCall, u.GetMe)
	route("PATCH "+v1+"/users/me", auth.SignedIn, u.PatchMe)
	route("POST "+v1+"/users/me/onboarding", auth.SignedIn, u.Onboard)
	route("GET "+v1+"/users/me/display-name-suggestions", auth.SignedIn, u.Suggestions)

	// 5.3 Orgs and courses. Public reads.
	route("GET "+v1+"/orgs", auth.PublicRead, c.ListOrgs)
	route("GET "+v1+"/orgs/{id}", auth.PublicRead, c.GetOrg)
	route("GET "+v1+"/orgs/{id}/courses", auth.PublicRead, c.ListOrgCourses)
	route("GET "+v1+"/courses", auth.PublicRead, c.ListCourses)
	route("GET "+v1+"/courses/{course}", auth.PublicRead, c.GetCourse)
	route("GET "+v1+"/courses/{course}/runs", auth.PublicRead, c.ListCourseRuns)
	route("GET "+v1+"/courses/{course}/runs/{rrr}", auth.PublicRead, c.GetCourseRun)

	// 5.4 Runs.
	route("GET "+v1+"/runs/{run}", auth.PublicRead, c.GetRun)

	// 5.7 Enrolment. /users/me/enrolments sits under /users/me, which the
	// on-boarding gate leaves open.
	route("POST "+v1+"/runs/{run}/enrolments", auth.Onboarded, e.Enrol)
	route("GET "+v1+"/users/me/enrolments", auth.SignedIn, e.ListMine)
	route("GET "+v1+"/enrolments/{id}", auth.Onboarded, e.Get)
	route("POST "+v1+"/enrolments/{id}/withdraw", auth.Onboarded, e.Withdraw)

	mux.Handle("/", web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return web.Problem(web.NotFound, "No such endpoint.")
	}))

	return web.Chain(mux,
		web.RequestIDMiddleware,
		web.ClientIPMiddleware(d.ClientIPHeader),
		web.AccessLog(d.Log),
		web.Recover(d.Log),
	)
}
