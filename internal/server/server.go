// Package server wires routes and middleware.
package server

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auditsearch"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/content"
	"github.com/coe-dsai-tilp/api/internal/enrolments"
	"github.com/coe-dsai-tilp/api/internal/idempotency"
	"github.com/coe-dsai-tilp/api/internal/internalapi"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/questionbank"
	"github.com/coe-dsai-tilp/api/internal/revisions"
	"github.com/coe-dsai-tilp/api/internal/roles"
	"github.com/coe-dsai-tilp/api/internal/runs"
	"github.com/coe-dsai-tilp/api/internal/settings"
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
	PublicBaseURL         string
	UploadStore           uploads.Store
	ContentHost           string
	ContentTokenSecret    []byte
	InternalServiceTokens map[string]string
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
	runHandlers := &runs.Handlers{Pool: d.Pool, Pager: d.Pager, PublicBaseURL: d.PublicBaseURL}
	contentHandlers := &content.Handlers{Pool: d.Pool, PublicBase: d.PublicBaseURL, ContentHost: d.ContentHost, TokenSecret: d.ContentTokenSecret}
	settingHandlers := &settings.Handlers{Pool: d.Pool}
	auditHandlers := &auditsearch.Handlers{Pool: d.Pool, Pager: d.Pager}
	internalHandlers := &internalapi.Handlers{Pool: d.Pool, Tokens: d.InternalServiceTokens, ContentTokenSecret: d.ContentTokenSecret}

	mux := http.NewServeMux()
	route := func(pattern string, p auth.Policy, h web.HandlerFunc) {
		if strings.HasPrefix(pattern, "POST ") {
			h = idempotency.Wrap(d.Pool, h)
		}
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
	route("GET "+v1+"/users/me/permissions", auth.PrivacyCall, internalHandlers.Permissions)
	mux.Handle("GET "+v1+"/internal/runs/{run}/scope", internalHandlers.Service("forum", internalHandlers.RunScope))
	mux.Handle("POST "+v1+"/internal/notices", idempotency.Wrap(d.Pool, internalHandlers.Service("forum", internalHandlers.Notice)))
	mux.Handle("GET "+v1+"/internal/gated-auth", internalHandlers.Service("content-host", internalHandlers.GatedAuth))
	route("GET "+v1+"/users/me/consents", auth.SignedIn, u.ListConsents)
	route("POST "+v1+"/users/me/consents", auth.SignedIn, u.CreateConsent)
	route("POST "+v1+"/users/me/erasure", auth.SignedIn, u.RequestErasure)
	route("GET "+v1+"/users/{id}", auth.Onboarded, u.GetUser)
	route("POST "+v1+"/users/search", auth.Onboarded, u.SearchUsers)
	route("POST "+v1+"/users/lookup", auth.Onboarded, u.LookupUsers)
	route("POST "+v1+"/users/{id}/suspend", auth.Onboarded, u.SuspendUser)
	route("POST "+v1+"/users/{id}/unsuspend", auth.Onboarded, u.UnsuspendUser)
	route("POST "+v1+"/users/{id}/identity-correction", auth.Onboarded, u.IdentityCorrection)
	route("GET "+v1+"/users/me/notices", auth.SignedIn, u.ListNotices)
	route("POST "+v1+"/users/me/notices/{id}/read", auth.SignedIn, u.MarkNoticeRead)
	// 5.2 Roles and grants.
	route("POST "+v1+"/role-grants", auth.Onboarded, roleHandlers.CreateGrants)
	route("GET "+v1+"/role-grants", auth.Onboarded, roleHandlers.ListGrants)
	route("GET "+v1+"/role-grants/{id}", auth.Onboarded, roleHandlers.GetGrant)
	route("POST "+v1+"/role-grants/search", auth.Onboarded, roleHandlers.SearchGrants)
	route("POST "+v1+"/role-grants/{id}/end", auth.Onboarded, roleHandlers.EndGrant)
	route("GET "+v1+"/roles", auth.SignedIn, roleHandlers.ListRoles)
	route("GET "+v1+"/roles/{name}", auth.SignedIn, roleHandlers.GetRole)
	route("POST "+v1+"/roles", auth.Onboarded, roleHandlers.CreateRole)
	route("PUT "+v1+"/roles/{name}", auth.Onboarded, roleHandlers.PutRole)
	// 5.3 Orgs and courses. Public reads.
	route("GET "+v1+"/orgs", auth.PublicRead, c.ListOrgs)
	route("GET "+v1+"/orgs/{id}", auth.PublicRead, c.GetOrg)
	route("GET "+v1+"/orgs/{id}/courses", auth.PublicRead, c.ListOrgCourses)
	route("GET "+v1+"/courses", auth.PublicRead, c.ListCourses)
	route("GET "+v1+"/courses/{course}", auth.PublicRead, c.GetCourse)
	route("GET "+v1+"/courses/{course}/runs", auth.PublicRead, c.ListCourseRuns)
	route("GET "+v1+"/courses/{course}/runs/{rrr}", auth.PublicRead, c.GetCourseRun)
	route("POST "+v1+"/orgs", auth.Onboarded, c.CreateOrg)
	route("PATCH "+v1+"/orgs/{id}", auth.Onboarded, c.PatchOrg)
	route("POST "+v1+"/orgs/{id}/courses", auth.Onboarded, c.CreateCourse)
	route("PATCH "+v1+"/courses/{course}", auth.Onboarded, c.PatchCourse)
	// 5.4 Runs.
	route("GET "+v1+"/runs/{run}", auth.PublicRead, c.GetRun)
	route("POST "+v1+"/courses/{course}/runs", auth.Onboarded, runHandlers.Create)
	route("GET "+v1+"/runs", auth.Onboarded, runHandlers.List)
	route("PATCH "+v1+"/runs/{run}", auth.Onboarded, runHandlers.Patch)
	route("POST "+v1+"/runs/{run}/submit", auth.Onboarded, runHandlers.ActionAs("submit"))
	route("POST "+v1+"/runs/{run}/approve", auth.Onboarded, runHandlers.ActionAs("approve"))
	route("POST "+v1+"/runs/{run}/reject", auth.Onboarded, runHandlers.ActionAs("reject"))
	route("POST "+v1+"/runs/{run}/archive", auth.Onboarded, runHandlers.ActionAs("archive"))
	route("POST "+v1+"/runs/{run}/suspend", auth.Onboarded, runHandlers.ActionAs("suspend"))
	route("POST "+v1+"/runs/{run}/restore", auth.Onboarded, runHandlers.ActionAs("restore"))
	route("POST "+v1+"/runs/{run}/revisions", auth.Onboarded, rev.Create)
	route("GET "+v1+"/runs/{run}/revisions", auth.Onboarded, rev.List)
	route("GET "+v1+"/runs/{run}/revisions/{rev_no}", auth.Onboarded, rev.One)
	route("GET "+v1+"/runs/{run}/schedule", auth.PublicRead, rev.Schedule)
	route("GET "+v1+"/runs/{run}/items", auth.PublicRead, contentHandlers.Outline)
	route("GET "+v1+"/runs/{run}/items/{item_id}", auth.PublicRead, contentHandlers.Item)
	route("GET "+v1+"/runs/{run}/items/{item_id}/files", auth.PublicRead, contentHandlers.File)
	route("GET "+v1+"/settings", auth.Onboarded, settingHandlers.GetAll)
	route("GET "+v1+"/settings/{key}", auth.Onboarded, settingHandlers.Get)
	route("PUT "+v1+"/settings/{key}", auth.Onboarded, settingHandlers.Put)
	route("POST "+v1+"/audit-events/search", auth.Onboarded, auditHandlers.Search)
	route("GET "+v1+"/audit-events", auth.Onboarded, auditHandlers.List)

	// 5.7 Enrolment. /users/me/enrolments sits under /users/me, which the
	// on-boarding gate leaves open.
	route("POST "+v1+"/runs/{run}/enrolments", auth.Onboarded, e.Enrol)
	route("GET "+v1+"/users/me/enrolments", auth.SignedIn, e.ListMine)
	route("GET "+v1+"/users/me/completed-courses", auth.SignedIn, e.ListCompleted)
	route("GET "+v1+"/users/me/withdrawals", auth.SignedIn, e.ListWithdrawals)
	route("GET "+v1+"/enrolments/{id}", auth.Onboarded, e.Get)
	route("POST "+v1+"/enrolments/{id}/withdraw", auth.Onboarded, e.Withdraw)
	route("GET "+v1+"/enrolments/{id}/progress", auth.Onboarded, e.ProgressList)
	route("PUT "+v1+"/enrolments/{id}/progress/{item_id}", auth.Onboarded, e.ProgressPut)
	route("POST "+v1+"/enrolments/{id}/complete", auth.Onboarded, e.Complete)
	route("GET "+v1+"/enrolments/{id}/certificate", auth.SignedIn, e.Certificate)
	route("GET "+v1+"/users/me/certificates", auth.SignedIn, e.ListCertificates)
	route("GET "+v1+"/jobs/{id}", auth.SignedIn, j.Get)
	route("POST "+v1+"/runs/{run}/uploads", auth.Onboarded, upload.CreateRunUpload)
	route("POST "+v1+"/courses/{course}/question-bank/uploads", auth.Onboarded, upload.CreateBankUpload)
	route("POST "+v1+"/courses/{course}/question-bank/versions", auth.Onboarded, qb.Build)
	route("GET "+v1+"/courses/{course}/question-bank", auth.Onboarded, qb.Get)
	route("GET "+v1+"/courses/{course}/question-bank/versions", auth.Onboarded, qb.List)
	route("GET "+v1+"/courses/{course}/question-bank/versions/{version_no}", auth.Onboarded, qb.One)
	route("PUT "+v1+"/uploads/{id}/parts/{n}", auth.SignedIn, upload.PutPart)
	route("GET "+v1+"/uploads/{id}", auth.SignedIn, upload.Get)
	route("POST "+v1+"/uploads/{id}/complete", auth.SignedIn, upload.Complete)
	route("DELETE "+v1+"/uploads/{id}", auth.SignedIn, upload.Delete)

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
