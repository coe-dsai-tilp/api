package forum

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// capabilitiesRoute answers also before on-boarding is finished, as /users/me does in Core.
const capabilitiesRoute = "GET /forum/api/v1/me/capabilities"

const permissionNames = "post.read,post.create,post.moderate,report.handle,run.write,content.read,grievance.handle,infraction.record,note.create,note.read"

var (
	allPermissionNames = strings.Split(permissionNames, ",")
	staffPermissions   = []string{
		"note.create", "note.read", "run.write", "post.moderate",
		"report.handle", "grievance.handle", "infraction.record",
	}
)

// Server hosts the standalone forum HTTP API. It never reads or writes Core's
// database: identity and fresh permissions come from Core on every request.
type Server struct {
	// Store is the forum DB abstraction. If nil and Pool is set, PGStore is used.
	Store Store
	// Pool and ErasurePool remain supported for callers constructing Server directly.
	Pool        *pgxpool.Pool
	ErasurePool *pgxpool.Pool

	Verifier auth.Verifier
	Core     CoreClient
	Pager    *web.Pager

	Idempotency         IdempotencyStore
	Attachments         AttachmentStore
	MaxAttachmentBytes  int64
	AllowedContentTypes map[string]bool

	// CallbackToken authenticates Core -> forum callbacks (/internal/erasures).
	// When empty, the outbound Core service token is accepted for local setups.
	CallbackToken string
	Logger        *slog.Logger
}

type requestState struct {
	Caller Caller
	Token  string
	Grants []Grant
}

type stateKey struct{}

func callerState(ctx context.Context) requestState {
	state, _ := ctx.Value(stateKey{}).(requestState)
	return state
}

func (s *Server) store() Store {
	if s.Store != nil {
		return s.Store
	}
	return NewPGStore(s.Pool, s.ErasurePool)
}

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return web.Logger
}

func (s *Server) pager() *web.Pager {
	if s.Pager != nil {
		return s.Pager
	}
	return web.NewPager([]byte("default-test-pager-secret-change-me"))
}

func (s *Server) callbackToken() string {
	if s.CallbackToken != "" {
		return s.CallbackToken
	}
	if c, ok := s.Core.(*Core); ok {
		return c.ServiceToken()
	}
	return ""
}

// Handler builds the forum HTTP handler with recovery, request IDs, access
// logging, security headers, and explicit route registration.
func (s *Server) Handler(origins []string) http.Handler {
	mux := http.NewServeMux()
	health := func(w http.ResponseWriter, r *http.Request) {
		if err := s.store().Ping(r.Context()); err != nil {
			_ = web.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		_ = web.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if s.Core == nil || s.Verifier == nil {
			_ = web.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		health(w, r)
	})

	// Public reference data.
	mux.Handle("GET /forum/api/v1/thread-types", web.HandlerFunc(s.threadTypes))

	// User routes: every call verifies the bearer token, resolves fresh caller
	// identity/permissions from Core, and uses the database in RLS-scoped transactions.
	s.userRoute(mux, capabilitiesRoute, false, s.capabilities)
	s.userRoute(mux, "POST /forum/api/v1/threads", true, s.createThread)
	s.userRoute(mux, "GET /forum/api/v1/threads", false, s.listThreads)
	s.userRoute(mux, "POST /forum/api/v1/threads/search", false, s.searchThreads)
	s.userRoute(mux, "GET /forum/api/v1/threads/{thread}", false, s.oneThread(s.getThread))
	s.userRoute(mux, "PATCH /forum/api/v1/threads/{thread}", false, s.oneThread(s.patchThread))
	s.userRoute(mux, "POST /forum/api/v1/threads/{thread}/status", false, s.oneThread(s.setThreadStatus))
	s.userRoute(mux, "POST /forum/api/v1/threads/{thread}/assign", false, s.oneThread(s.assignThread))
	s.userRoute(mux, "PUT /forum/api/v1/threads/{thread}/participants", false, s.oneThread(s.setParticipants))
	s.userRoute(mux, "GET /forum/api/v1/threads/{thread}/events", false, s.threadEvents)

	s.userRoute(mux, "GET /forum/api/v1/threads/{thread}/replies", false, s.listReplies)
	s.userRoute(mux, "POST /forum/api/v1/threads/{thread}/replies", true, wholeInTx(s.createReply))
	s.userRoute(mux, "PATCH /forum/api/v1/replies/{id}", false, s.oneReply(s.patchReply))
	s.userRoute(mux, "POST /forum/api/v1/replies/{id}/status", false, s.oneReply(s.setReplyStatus))

	s.userRoute(mux, "GET /forum/api/v1/threads/{thread}/attachments", false, wholeInTx(s.listAttachments))
	s.userRoute(mux, "POST /forum/api/v1/threads/{thread}/attachments", true, wholeInTx(s.createAttachment))
	s.userRoute(mux, "GET /forum/api/v1/attachments/{id}", false, wholeInTx(s.getAttachment))
	s.userRoute(mux, "GET /forum/api/v1/attachments/{id}/download", false, wholeInTx(s.downloadAttachment))

	s.userRoute(mux, "POST /forum/api/v1/infractions", true, s.createInfraction)
	s.userRoute(mux, "GET /forum/api/v1/infractions", false, s.listInfractions)
	s.userRoute(mux, "GET /forum/api/v1/infractions/{id}", false, s.oneInfraction(s.getInfraction))
	s.userRoute(mux, "POST /forum/api/v1/infractions/{id}/overturn", false, s.oneInfraction(s.overturnInfraction))

	// Internal Core -> forum callbacks.
	s.internalRoute(mux, "POST /forum/api/v1/internal/erasures", s.eraseUser)
	s.internalRoute(mux, "POST /forum/api/v1/internal/notes", s.createInternalNote)

	return web.Chain(
		mux,
		web.Recover(s.logger()),
		web.RequestIDMiddleware,
		web.AccessLog(s.logger()),
		web.SecurityHeaders(origins),
		web.CheckURL,
	)
}

// inTx runs fn in one transaction of the caller. Nothing in fn may call Core: the
// transaction holds a database connection, and with a slow Core there would soon be
// none left.
type inTx func(fn func(Tx) error) error

// userHandler answers a call of a User. It writes the answer after the transaction, so
// nobody is told of work that was not saved.
type userHandler func(w http.ResponseWriter, r *http.Request, db inTx) error

// wholeInTx is for a handler that needs nothing from Core. Its answer is held back
// until the commit.
func wholeInTx(fn func(http.ResponseWriter, *http.Request, Tx) error) userHandler {
	return func(w http.ResponseWriter, r *http.Request, db inTx) error {
		rec := &respRecorder{header: http.Header{}}
		if err := db(func(tx Tx) error { return fn(rec, r, tx) }); err != nil {
			return err
		}
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		writeSavedResponse(w, SavedResponse{Status: rec.status, Headers: rec.header, Body: rec.body.Bytes()})
		return nil
	}
}

func (s *Server) userRoute(mux *http.ServeMux, pattern string, idempotent bool, fn userHandler) {
	mux.Handle(pattern, web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		token, err := bearer(r)
		if err != nil {
			return err
		}
		if s.Verifier == nil || s.Core == nil {
			return web.Problem(ServiceUnavailable, "Authentication service is not configured.")
		}
		if _, err := s.Verifier.Verify(r.Context(), token); err != nil {
			return web.Problem(web.Unauthenticated, "The token is invalid or expired.").Header("WWW-Authenticate", `Bearer error="invalid_token"`)
		}
		caller, grants, err := s.Core.Caller(r.Context(), token, allPermissionNames)
		switch {
		case errors.Is(err, ErrCoreUnauthenticated):
			return web.Problem(web.Unauthenticated, "The token is invalid or expired.").Header("WWW-Authenticate", `Bearer error="invalid_token"`)
		case errors.Is(err, ErrCoreUserErased):
			return web.Problem(web.UserErased, "This account was erased.")
		case errors.Is(err, ErrCoreUserSuspended):
			return web.Problem(web.UserSuspended, "The account is suspended.")
		case err != nil:
			s.logger().ErrorContext(r.Context(), "core caller verification failed", "request_id", web.RequestID(r.Context()), "err", err)
			return web.Problem(ServiceUnavailable, "Core could not verify this request.")
		}
		// Core's on-boarding gate. As there, a suspended User keeps what they may still do.
		if caller.Onboarding && !caller.Suspended && pattern != capabilitiesRoute {
			return web.Problem(web.OnboardingRequired, "Finish on-boarding first: POST /api/v1/users/me/onboarding.")
		}

		ctx := context.WithValue(r.Context(), stateKey{}, requestState{Caller: caller, Token: token, Grants: grants})
		r = r.WithContext(ctx)
		run := func(rw http.ResponseWriter, req *http.Request) error {
			return fn(rw, req, func(work func(Tx) error) error {
				return s.store().WithTx(req.Context(), caller.ID, grants, func(tx Tx) error {
					return mapDBError(work(tx))
				})
			})
		}
		if idempotent {
			return s.withIdempotency(caller.ID, w, r, run)
		}
		return run(w, r)
	}))
}

func (s *Server) internalRoute(mux *http.ServeMux, pattern string, fn web.HandlerFunc) {
	mux.Handle(pattern, web.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		expected := s.callbackToken()
		if expected == "" {
			return web.Problem(web.Unauthenticated, "A service credential is required.")
		}
		token, err := bearer(r)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
			return web.Problem(web.Unauthenticated, "The service credential is invalid.")
		}
		return fn(w, r)
	}))
}

func bearer(r *http.Request) (string, error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", web.Problem(web.Unauthenticated, "Send Authorization: Bearer <token>.").Header("WWW-Authenticate", "Bearer")
	}
	return strings.TrimSpace(token), nil
}

func readJSON(r *http.Request, dst any) error {
	_, err := web.ReadBody(r, dst, false, web.MediaJSON)
	return err
}

func readPatchJSON(r *http.Request, dst any) error {
	_, err := web.ReadBody(r, dst, false, web.MediaJSON, web.MediaMergePatch)
	return err
}

func (s *Server) threadTypes(w http.ResponseWriter, r *http.Request) error {
	items, err := s.store().ListThreadTypes(r.Context())
	if err != nil {
		return mapDBError(err)
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request, _ inTx) error {
	state := callerState(r.Context())
	if state.Caller.Suspended {
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, map[string]any{
			"create":            []string{"grievance"},
			"handle":            []string{},
			"infraction_record": false,
			"suspended":         true,
		})
	}
	if state.Caller.Onboarding {
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, map[string]any{
			"create":              []string{},
			"handle":              []string{},
			"infraction_record":   false,
			"suspended":           false,
			"onboarding_required": true,
		})
	}
	run := strings.TrimSpace(r.URL.Query().Get("run"))
	var scope *RunScope
	if run != "" {
		found, err := s.findRun(r.Context(), run)
		if err != nil {
			return err
		}
		scope = found
	}
	create, handle := []string{}, []string{}
	for _, t := range []string{"discussion", "post_report", "content_report", "grievance", "staff_note"} {
		switch t {
		case "discussion":
			if allowed(state.Grants, "post.create", scope) {
				create = append(create, t)
			}
		case "post_report":
			if allowed(state.Grants, "post.read", scope) {
				create = append(create, t)
			}
		case "content_report":
			if allowed(state.Grants, "content.read", scope) {
				create = append(create, t)
			}
		case "grievance":
			create = append(create, t)
		case "staff_note":
			if allowed(state.Grants, "note.create", scope) {
				create = append(create, t)
			}
		}
	}
	for _, pair := range [][2]string{
		{"post_report", "report.handle"},
		{"content_report", "run.write"},
		{"grievance", "grievance.handle"},
		{"discussion", "post.moderate"},
		{"staff_note", "note.read"},
	} {
		if allowed(state.Grants, pair[1], scope) {
			handle = append(handle, pair[0])
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"create":            create,
		"handle":            handle,
		"infraction_record": allowed(state.Grants, "infraction.record", scope),
		"suspended":         false,
	})
}

func allowed(grants []Grant, permission string, scope *RunScope) bool {
	for _, grant := range grants {
		if grant.Permission != permission {
			continue
		}
		if grant.ScopeType == "platform" {
			return true
		}
		if scope == nil || grant.ScopeID == nil {
			continue
		}
		switch grant.ScopeType {
		case "run":
			if *grant.ScopeID == scope.Run.ID {
				return true
			}
		case "course":
			if *grant.ScopeID == scope.Course.ID {
				return true
			}
		case "org":
			if *grant.ScopeID == scope.Org.ID {
				return true
			}
		}
	}
	return false
}

func isStaff(grants []Grant, scope *RunScope) bool {
	for _, g := range grants {
		isStaffPerm := false
		for _, p := range staffPermissions {
			if g.Permission == p {
				isStaffPerm = true
				break
			}
		}
		if !isStaffPerm {
			continue
		}
		if scope == nil || allowed(grants, g.Permission, scope) {
			return true
		}
	}
	return false
}

// isThreadHandler mirrors pgdb's forum_is_handler(t), including self-exclusion
// for post_report/grievance authors, excluded_id, and active staff check on notes.
func isThreadHandler(grants []Grant, userID string, th ThreadRecord) bool {
	if th.ExcludedID != nil && *th.ExcludedID == userID {
		return false
	}
	scope := scopeFor(th.RunID, th.CourseID, th.OrgID)
	switch th.Type {
	case "discussion":
		return allowed(grants, "post.moderate", scope)
	case "post_report":
		return th.AuthorID != userID && allowed(grants, "report.handle", scope)
	case "content_report":
		return allowed(grants, "run.write", scope)
	case "grievance":
		return th.AuthorID != userID && allowed(grants, "grievance.handle", scope)
	case "staff_note":
		return th.AuthorID == userID && isStaff(grants, scope)
	default:
		return false
	}
}

func narrowRunsForCaller(grants []Grant) (narrow bool, runIDs []string) {
	seen := map[string]bool{}
	for _, g := range grants {
		switch g.Permission {
		case "post.read", "post.moderate", "report.handle", "run.write", "grievance.handle", "note.read", "infraction.record":
		default:
			continue
		}
		if g.ScopeType != "run" || g.ScopeID == nil {
			return false, nil
		}
		id := strings.ToLower(*g.ScopeID)
		if !seen[id] {
			seen[id] = true
			runIDs = append(runIDs, id)
		}
	}
	return true, runIDs
}

// findRun asks Core where the Run is that the caller named. Core gives this for every
// Run, so a Run that Core does not show to the caller is refused here, like one that
// does not exist. Who works on the Run or takes part in it knows of it already. A
// suspended User is not checked, because Core hides their grants, so the forum cannot
// tell which Runs are theirs. They can only file a grievance.
func (s *Server) findRun(ctx context.Context, run string) (*RunScope, error) {
	scope, err := s.Core.RunScope(ctx, run, web.RequestID(ctx))
	if err != nil {
		return nil, coreProblem(err)
	}
	state := callerState(ctx)
	if !state.Caller.Suspended && !knowsRun(state.Grants, &scope) {
		if err := s.Core.CheckRunVisible(ctx, state.Token, scope.Run.ID); err != nil {
			return nil, coreProblem(err)
		}
	}
	return &scope, nil
}

func knowsRun(grants []Grant, scope *RunScope) bool {
	for _, g := range grants {
		if g.ScopeType == "run" && g.ScopeID != nil && *g.ScopeID == scope.Run.ID {
			return true
		}
	}
	return isStaff(grants, scope)
}

func coreProblem(err error) error {
	var ce *CoreError
	if errors.As(err, &ce) && ce.Status == http.StatusNotFound {
		return web.Problem(web.NotFound, "No such run.")
	}
	return web.Problem(ServiceUnavailable, "Core could not verify this request.")
}
