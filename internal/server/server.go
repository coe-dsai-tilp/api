// Package server wires routes and middleware.
package server

import (
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/content"
	"github.com/coe-dsai-tilp/api/internal/enrolments"
	"github.com/coe-dsai-tilp/api/internal/idempotency"
	"github.com/coe-dsai-tilp/api/internal/internalapi"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/platform"
	"github.com/coe-dsai-tilp/api/internal/questionbank"
	"github.com/coe-dsai-tilp/api/internal/revisions"
	"github.com/coe-dsai-tilp/api/internal/roles"
	"github.com/coe-dsai-tilp/api/internal/runs"
	"github.com/coe-dsai-tilp/api/internal/service"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/users"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Deps are what the server needs.
type Deps struct {
	Pool                  *pgxpool.Pool
	Verifier              auth.Verifier
	Pager                 *web.Pager
	Log                   *slog.Logger
	ClientIPHeader        string
	CORSOrigins           []string
	CourseSearchRateLimit int
	// UserSearchRateLimit is the same for POST /users/search, per User.
	UserSearchRateLimit int
	PublicBaseURL       string
	UploadStore         uploads.Store
	ContentSigner       content.Signer
	Services            service.Credentials
	Forum               *runs.ForumNoteClient
}

// New builds the HTTP handler.
func New(d Deps) http.Handler {
	a := &auth.Authenticator{Verifier: d.Verifier, Pool: d.Pool, Log: d.Log}
	u := &users.Handlers{Pool: d.Pool, Pager: d.Pager, Log: d.Log}
	roleHandlers := &roles.Handlers{Pool: d.Pool, Pager: d.Pager}
	c := &catalogue.Handlers{Pool: d.Pool, Pager: d.Pager, PublicBaseURL: d.PublicBaseURL}
	e := &enrolments.Handlers{Pool: d.Pool, Pager: d.Pager, Log: d.Log, UploadStore: d.UploadStore}
	j := &jobs.Handlers{Pool: d.Pool}
	upload := &uploads.Handlers{Pool: d.Pool, Store: d.UploadStore}
	qb := &questionbank.Handlers{Pool: d.Pool, Pager: d.Pager}
	rev := &revisions.Handlers{Pool: d.Pool, Pager: d.Pager}
	rn := &runs.Handlers{Pool: d.Pool, Pager: d.Pager, Log: d.Log, PublicBaseURL: d.PublicBaseURL, Forum: d.Forum}
	ct := &content.Handlers{Pool: d.Pool, PublicBaseURL: d.PublicBaseURL, Signer: d.ContentSigner}
	pf := &platform.Handlers{Pool: d.Pool, Pager: d.Pager}
	in := &internalapi.Handlers{Pool: d.Pool}
	idem := &idempotency.Store{Pool: d.Pool, Log: d.Log}

	mux := http.NewServeMux()
	route := func(pattern string, p auth.Policy, h web.HandlerFunc) {
		mux.Handle(pattern, a.Guard(p, h))
	}
	// act is route for a POST that creates, starts a Job or acts: it honours
	// Idempotency-Key (api.md section 1, Retries).
	act := func(pattern string, p auth.Policy, h web.HandlerFunc) {
		mux.Handle(pattern, a.Guard(p, idem.Wrap(h)))
	}
	internal := func(pattern string, services []string, h web.HandlerFunc) {
		mux.Handle(pattern, d.Services.Guard(services, h))
	}
	// shared is a public path that also takes the listed services' tokens
	// (api-internal.md section 4). Anything else goes to the User route.
	shared := func(pattern string, services []string, forService, forUser web.HandlerFunc) {
		svc, usr := d.Services.Guard(services, forService), a.Guard(auth.Onboarded, idem.Wrap(forUser))
		mux.Handle(pattern, web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			if d.Services.FromRequest(r) != "" {
				return svc(w, r)
			}
			usr.ServeHTTP(w, r)
			return nil
		}))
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
	route("GET "+v1+"/users/me/consents", auth.PrivacyCall, u.ListConsents)
	act("POST "+v1+"/users/me/consents", auth.PrivacyCall, u.CreateConsent)
	act("POST "+v1+"/users/me/erasure", auth.PrivacyCall, u.RequestErasure)
	route("GET "+v1+"/users/{id}", auth.Onboarded, u.GetUser)
	// Limited per User (M23). The limit is inside the guard, which knows the
	// caller, and outside idempotency, so replays count and a 429 is not stored.
	mux.Handle("POST "+v1+"/users/search", a.Guard(auth.Onboarded, web.RateLimitBy(d.UserSearchRateLimit,
		func(r *http.Request) string { return auth.Caller(r.Context()).User.ID }, idem.Wrap(u.SearchUsers))))
	shared("POST "+v1+"/users/lookup", []string{service.Forum}, u.LookupNames, u.LookupUsers)
	act("POST "+v1+"/users/{id}/suspend", auth.Onboarded, u.SuspendUser)
	act("POST "+v1+"/users/{id}/unsuspend", auth.Onboarded, u.UnsuspendUser)
	act("POST "+v1+"/users/{id}/identity-correction", auth.Onboarded, u.IdentityCorrection)
	route("GET "+v1+"/users/me/notices", auth.PrivacyCall, u.ListNotices)
	act("POST "+v1+"/users/me/notices/{id}/read", auth.PrivacyCall, u.MarkNoticeRead)
	// 5.2 Roles and grants.
	act("POST "+v1+"/role-grants", auth.Onboarded, roleHandlers.CreateGrants)
	route("GET "+v1+"/role-grants", auth.Onboarded, roleHandlers.ListGrants)
	route("GET "+v1+"/role-grants/{id}", auth.Onboarded, roleHandlers.GetGrant)
	route("POST "+v1+"/role-grants/search", auth.Onboarded, roleHandlers.SearchGrants)
	act("POST "+v1+"/role-grants/{id}/end", auth.Onboarded, roleHandlers.EndGrant)
	route("GET "+v1+"/roles", auth.SignedIn, roleHandlers.ListRoles)
	route("GET "+v1+"/roles/{name}", auth.SignedIn, roleHandlers.GetRole)
	act("POST "+v1+"/roles", auth.Onboarded, roleHandlers.CreateRole)
	route("PUT "+v1+"/roles/{name}", auth.Onboarded, roleHandlers.PutRole)
	// 5.3 Orgs and courses. Public reads.
	route("GET "+v1+"/orgs", auth.PublicRead, c.ListOrgs)
	route("GET "+v1+"/orgs/{id}", auth.PublicRead, c.GetOrg)
	route("GET "+v1+"/orgs/{id}/courses", auth.PublicRead, c.ListOrgCourses)
	route("GET "+v1+"/courses", auth.PublicRead, c.ListCourses)
	route("POST "+v1+"/courses/search", auth.PublicRead, c.SearchCourses)
	route("GET "+v1+"/courses/{course}", auth.PublicRead, c.GetCourse)
	route("GET "+v1+"/courses/{course}/runs", auth.PublicRead, c.ListCourseRuns)
	route("GET "+v1+"/courses/{course}/runs/{rrr}", auth.PublicRead, c.GetCourseRun)
	act("POST "+v1+"/orgs", auth.Onboarded, c.CreateOrg)
	route("PATCH "+v1+"/orgs/{id}", auth.Onboarded, c.PatchOrg)
	act("POST "+v1+"/orgs/{id}/courses", auth.Onboarded, c.CreateCourse)
	route("PATCH "+v1+"/courses/{course}", auth.Onboarded, c.PatchCourse)
	// 5.4 Runs.
	route("GET "+v1+"/runs/{run}", auth.PublicRead, c.GetRun)
	act("POST "+v1+"/courses/{course}/runs", auth.Onboarded, rn.Create)
	route("GET "+v1+"/runs", auth.Onboarded, rn.List)
	route("PATCH "+v1+"/runs/{run}", auth.Onboarded, rn.Patch)
	act("POST "+v1+"/runs/{run}/submit", auth.Onboarded, rn.Submit)
	act("POST "+v1+"/runs/{run}/approve", auth.Onboarded, rn.Approve)
	act("POST "+v1+"/runs/{run}/reject", auth.Onboarded, rn.Reject)
	act("POST "+v1+"/runs/{run}/archive", auth.Onboarded, rn.Archive)
	act("POST "+v1+"/runs/{run}/suspend", auth.Onboarded, rn.Suspend)
	act("POST "+v1+"/runs/{run}/restore", auth.Onboarded, rn.Restore)
	act("POST "+v1+"/runs/{run}/revisions", auth.Onboarded, rev.Create)
	route("GET "+v1+"/runs/{run}/revisions", auth.Onboarded, rev.List)
	route("GET "+v1+"/runs/{run}/revisions/{rev_no}", auth.Onboarded, rev.One)
	route("GET "+v1+"/runs/{run}/schedule", auth.PublicRead, rev.Schedule)

	// 5.6 Reading content (flow 3). Anonymous callers allowed.
	route("GET "+v1+"/runs/{run}/items", auth.PublicRead, ct.Outline)
	route("GET "+v1+"/runs/{run}/items/{item_id}", auth.PublicRead, ct.Item)
	route("GET "+v1+"/runs/{run}/items/{item_id}/files", auth.PublicRead, ct.File)

	// 5.7 Enrolment. /users/me/enrolments sits under /users/me, which the
	// on-boarding gate leaves open.
	act("POST "+v1+"/runs/{run}/enrolments", auth.Onboarded, e.Enrol)
	route("GET "+v1+"/users/me/enrolments", auth.SignedIn, e.ListMine)
	route("GET "+v1+"/users/me/completed-courses", auth.SignedIn, e.ListCompleted)
	route("GET "+v1+"/users/me/withdrawals", auth.SignedIn, e.ListWithdrawals)
	route("GET "+v1+"/enrolments/{id}", auth.Onboarded, e.Get)
	act("POST "+v1+"/enrolments/{id}/withdraw", auth.Onboarded, e.Withdraw)
	route("GET "+v1+"/enrolments/{id}/progress", auth.Onboarded, e.ProgressList)
	route("PUT "+v1+"/enrolments/{id}/progress/{item_id}", auth.Onboarded, e.ProgressPut)
	act("POST "+v1+"/enrolments/{id}/complete", auth.Onboarded, e.Complete)
	route("GET "+v1+"/enrolments/{id}/certificate", auth.SignedIn, e.Certificate)
	route("GET "+v1+"/users/me/certificates", auth.SignedIn, e.ListCertificates)
	route("GET "+v1+"/jobs/{id}", auth.PrivacyCall, j.Get)
	act("POST "+v1+"/runs/{run}/uploads", auth.Onboarded, upload.CreateRunUpload)
	act("POST "+v1+"/courses/{course}/question-bank/uploads", auth.Onboarded, upload.CreateBankUpload)
	act("POST "+v1+"/courses/{course}/question-bank/versions", auth.Onboarded, qb.Build)
	route("GET "+v1+"/courses/{course}/question-bank", auth.Onboarded, qb.Get)
	route("GET "+v1+"/courses/{course}/question-bank/versions", auth.Onboarded, qb.List)
	route("GET "+v1+"/courses/{course}/question-bank/versions/{version_no}", auth.Onboarded, qb.One)
	route("PUT "+v1+"/uploads/{id}/parts/{n}", auth.SignedIn, upload.PutPart)
	route("GET "+v1+"/uploads/{id}", auth.SignedIn, upload.Get)
	act("POST "+v1+"/uploads/{id}/complete", auth.SignedIn, upload.Complete)
	route("DELETE "+v1+"/uploads/{id}", auth.SignedIn, upload.Delete)

	// 5.9 Platform.
	route("GET "+v1+"/settings", auth.Onboarded, pf.ListSettings)
	route("GET "+v1+"/settings/{key}", auth.Onboarded, pf.GetSetting)
	route("PUT "+v1+"/settings/{key}", auth.Onboarded, pf.PutSetting)
	route("POST "+v1+"/audit-events/search", auth.Onboarded, pf.SearchAudit)
	route("GET "+v1+"/audit-events", auth.Onboarded, pf.ListAudit)

	// Internal API (api-internal.md section 4). /users/me/permissions uses
	// the User's own token; a suspended User is answered too.
	route("GET "+v1+"/users/me/permissions", auth.PrivacyCall, in.Permissions)
	internal("GET /internal/runs/{run}/scope", []string{service.Forum}, in.RunScope)
	internal("GET /internal/runs/settings", []string{service.Search}, in.RunSettings)
	internal("POST /internal/notices", []string{service.Forum}, in.Notice)
	internal("GET /internal/permission-holders", []string{service.Forum}, in.PermissionHolders)
	internal("GET /internal/gated-auth", []string{service.Content}, in.GatedAuth)

	mux.Handle("/", web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return web.Problem(web.NotFound, "No such endpoint.")
	}))

	return web.Chain(mux,
		web.RequestIDMiddleware,
		web.ClientIPMiddleware(d.ClientIPHeader),
		web.AccessLog(d.Log),
		web.Recover(d.Log),
		web.SecurityHeaders(d.CORSOrigins),
		web.CheckURL,
		// Last, so a 429 is logged and carries the headers above.
		web.CourseSearchRateLimit(d.CourseSearchRateLimit),
	)
}
