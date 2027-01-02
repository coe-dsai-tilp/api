// Package web holds the HTTP rules every endpoint shares (commons
// docs/api.md section 1): problem details, request ids, JSON bodies, ETags,
// cursor pagination and the client IP.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// ProblemBase is the fixed prefix of every problem type. api.md marks the
// value as a placeholder until release, so it comes from configuration.
var ProblemBase = "https://commons.example/problems/"

// Kind is one row of the problem type table in api.md section 1, Errors.
// Clients branch on the type, never on the title.
type Kind struct {
	Suffix string
	Status int
	Title  string
}

// The problem types this service returns so far. The list in api.md is the
// authority; add a type here only when it is in that table.
var (
	MalformedRequest       = Kind{"malformed-request", 400, "The request could not be read"}
	Validation             = Kind{"validation", 422, "The request failed validation"}
	Unauthenticated        = Kind{"unauthenticated", 401, "Authentication is required"}
	Forbidden              = Kind{"forbidden", 403, "You may not do this"}
	NotFound               = Kind{"not-found", 404, "Not found"}
	UserErased             = Kind{"user-erased", 410, "The user was erased"}
	UnsupportedMediaType   = Kind{"unsupported-media-type", 415, "Unsupported media type"}
	OnboardingRequired     = Kind{"onboarding-required", 403, "On-boarding is not finished"}
	EmailNotAllowed        = Kind{"email-not-allowed", 403, "This email address is not allowed"}
	UserSuspended          = Kind{"user-suspended", 403, "The account is suspended"}
	IdentityLocked         = Kind{"identity-locked", 409, "Identity fields are locked"}
	InvalidTransition      = Kind{"invalid-transition", 409, "The resource is not in a state that allows this action"}
	UploadTooLarge         = Kind{"upload-too-large", 413, "The upload is too large"}
	DigestMismatch         = Kind{"digest-mismatch", 422, "The part digest does not match"}
	UploadClosed           = Kind{"upload-closed", 409, "The upload is closed"}
	UploadIncomplete       = Kind{"upload-incomplete", 409, "The upload is incomplete"}
	UploadUnusable         = Kind{"upload-unusable", 409, "The upload cannot be used"}
	ItemIDsInUse           = Kind{"item-ids-in-use", 409, "Revision drops item ids that are in use"}
	EnrolmentClosed        = Kind{"enrolment-closed", 409, "Enrolment is closed"}
	RunFull                = Kind{"run-full", 409, "The run is full"}
	AlreadyEnrolled        = Kind{"already-enrolled", 409, "Already enrolled"}
	RoleAlreadyHeld        = Kind{"role-already-held", 409, "The user already holds this role"}
	PreconditionRequired   = Kind{"precondition-required", 428, "If-Match is required"}
	PreconditionFailed     = Kind{"precondition-failed", 412, "The resource has changed"}
	IdempotencyKeyReuse    = Kind{"idempotency-key-reuse", 422, "The Idempotency-Key was used with a different request"}
	IdempotencyInProgress  = Kind{"idempotency-in-progress", 409, "A request with this Idempotency-Key is still running"}
	RateLimited            = Kind{"rate-limited", 429, "Too many requests"}
	ReauthenticationNeeded = Kind{"reauthentication-required", 401, "A recent sign-in is required"}
	EnrolmentRequired      = Kind{"enrolment-required", 403, "Enrolment is required"}
	SignInRequired         = Kind{"sign-in-required", 401, "Sign in to read this"}
	NotYetAvailable        = Kind{"not-yet-available", 403, "Not yet available"}
	Internal               = Kind{"internal", 500, "Internal error"}
)

// Error is a problem a handler returns. The adapter in Handle writes it.
type Error struct {
	Kind   Kind
	Detail string
	// Extra members, such as "errors" for validation or "missing".
	Extra map[string]any
	// Headers to add, such as WWW-Authenticate.
	Headers map[string]string
}

func (e *Error) Error() string { return e.Kind.Suffix + ": " + e.Detail }

// Problem makes an Error.
func Problem(k Kind, detail string) *Error { return &Error{Kind: k, Detail: detail} }

// With adds an extra member and returns the same Error.
func (e *Error) With(key string, v any) *Error {
	if e.Extra == nil {
		e.Extra = map[string]any{}
	}
	e.Extra[key] = v
	return e
}

// Header adds a response header and returns the same Error.
func (e *Error) Header(key, v string) *Error {
	if e.Headers == nil {
		e.Headers = map[string]string{}
	}
	e.Headers[key] = v
	return e
}

// FieldError is one entry of the "errors" member of a validation problem.
// Pointer is an RFC 6901 JSON pointer into the request body, or a query
// parameter name prefixed with "?".
type FieldError struct {
	Pointer string `json:"pointer"`
	Message string `json:"message"`
}

// Invalid makes a 422 validation problem from field errors.
func Invalid(errs ...FieldError) *Error {
	detail := "The request failed validation."
	if len(errs) == 1 {
		detail = errs[0].Message
	}
	return Problem(Validation, detail).With("errors", errs)
}

// InvalidField is Invalid for one field.
func InvalidField(pointer, format string, args ...any) *Error {
	return Invalid(FieldError{Pointer: pointer, Message: fmt.Sprintf(format, args...)})
}

// Body is the problem details object of e, without the members of a request.
func (e *Error) Body() map[string]any {
	body := map[string]any{}
	for k, v := range e.Extra {
		body[k] = v
	}
	body["type"] = ProblemBase + e.Kind.Suffix
	body["title"] = e.Kind.Title
	body["status"] = e.Kind.Status
	if e.Detail != "" {
		body["detail"] = e.Detail
	}
	return body
}

// WriteProblem writes p as application/problem+json.
func WriteProblem(w http.ResponseWriter, r *http.Request, p *Error) {
	body := p.Body()
	body["instance"] = r.URL.Path
	body["request_id"] = RequestID(r.Context())

	for k, v := range p.Headers {
		w.Header().Set(k, v)
	}
	if p.Kind.Status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(p.Kind.Status)
	_ = json.NewEncoder(w).Encode(body)
}

// HandlerFunc is an endpoint that may fail with an error. An *Error becomes
// its problem; any other error becomes 500 internal, and its text is logged,
// never sent.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Logger is used by Handle to log unexpected errors.
var Logger = slog.Default()

func (h HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h(w, r)
	if err == nil {
		return
	}
	var p *Error
	if errors.As(err, &p) {
		WriteProblem(w, r, p)
		return
	}
	Logger.ErrorContext(r.Context(), "request failed",
		"request_id", RequestID(r.Context()), "path", r.URL.Path, "err", err)
	WriteProblem(w, r, Problem(Internal, ""))
}
