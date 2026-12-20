package httpx

import (
	"encoding/json"
	"net/http"
)

// ProblemBase is the fixed base of every problem type (api.md section 1,
// Errors). The docs mark it as a placeholder: the real base is fixed before
// release and never depends on the request host.
const ProblemBase = "https://commons.example/problems/"

// Kind is one row of the problem table in api.md section 1.
type Kind struct {
	Suffix string
	Status int
	Title  string
}

// The problem kinds of api.md section 1. Clients branch on the type, never on
// the title or detail.
var (
	Malformed                = Kind{"malformed-request", 400, "Malformed request"}
	Validation               = Kind{"validation", 422, "Validation failed"}
	Unauthenticated          = Kind{"unauthenticated", 401, "Authentication required"}
	Forbidden                = Kind{"forbidden", 403, "Forbidden"}
	NotFound                 = Kind{"not-found", 404, "Not found"}
	UserErased               = Kind{"user-erased", 410, "User erased"}
	UnsupportedMediaType     = Kind{"unsupported-media-type", 415, "Unsupported media type"}
	OnboardingRequired       = Kind{"onboarding-required", 403, "On-boarding required"}
	EmailNotAllowed          = Kind{"email-not-allowed", 403, "Email not allowed"}
	UserSuspended            = Kind{"user-suspended", 403, "User suspended"}
	IdentityLocked           = Kind{"identity-locked", 409, "Identity locked"}
	InvalidTransition        = Kind{"invalid-transition", 409, "Invalid state transition"}
	ItemIDsInUse             = Kind{"item-ids-in-use", 409, "Revision drops item ids that are in use"}
	EnrolmentClosed          = Kind{"enrolment-closed", 409, "Enrolment closed"}
	RunFull                  = Kind{"run-full", 409, "Run is full"}
	AlreadyEnrolled          = Kind{"already-enrolled", 409, "Already enrolled"}
	EnrolmentRequired        = Kind{"enrolment-required", 403, "Enrolment required"}
	SignInRequired           = Kind{"sign-in-required", 401, "Sign-in required"}
	NotYetAvailable          = Kind{"not-yet-available", 403, "Not yet available"}
	UploadTooLarge           = Kind{"upload-too-large", 413, "Upload too large"}
	DigestMismatch           = Kind{"digest-mismatch", 422, "Digest mismatch"}
	UploadClosed             = Kind{"upload-closed", 409, "Upload closed"}
	UploadIncomplete         = Kind{"upload-incomplete", 409, "Upload incomplete"}
	UploadUnusable           = Kind{"upload-unusable", 409, "Upload unusable"}
	PreconditionRequired     = Kind{"precondition-required", 428, "Precondition required"}
	PreconditionFailed       = Kind{"precondition-failed", 412, "Precondition failed"}
	IdempotencyKeyReuse      = Kind{"idempotency-key-reuse", 422, "Idempotency key reused with a different body"}
	IdempotencyInProgress    = Kind{"idempotency-in-progress", 409, "Request with this idempotency key is in progress"}
	ReauthenticationRequired = Kind{"reauthentication-required", 401, "Recent sign-in required"}
	RateLimited              = Kind{"rate-limited", 429, "Rate limited"}
	Internal                 = Kind{"internal", 500, "Internal error"}
)

// Problem is an RFC 9457 problem details object. Extra members depend on the
// type (for example item_ids or errors) and are merged into the top level.
type Problem struct {
	Type      string
	Title     string
	Status    int
	Detail    string
	Instance  string
	RequestID string
	Extra     map[string]any
}

// MarshalJSON writes the standard members plus the extra ones. A standard
// member can never be overwritten by an extra one.
func (p Problem) MarshalJSON() ([]byte, error) {
	m := map[string]any{
		"type":       p.Type,
		"title":      p.Title,
		"status":     p.Status,
		"request_id": p.RequestID,
	}
	if p.Detail != "" {
		m["detail"] = p.Detail
	}
	if p.Instance != "" {
		m["instance"] = p.Instance
	}
	for k, v := range p.Extra {
		if _, taken := m[k]; !taken {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// WriteProblem answers with application/problem+json. Every 401 carries
// WWW-Authenticate: Bearer; a caller that wants an error code sets the header
// itself before calling.
func WriteProblem(w http.ResponseWriter, r *http.Request, k Kind, detail string, extra map[string]any) {
	p := Problem{
		Type:      ProblemBase + k.Suffix,
		Title:     k.Title,
		Status:    k.Status,
		Detail:    detail,
		Instance:  r.URL.Path,
		RequestID: RequestIDFrom(r.Context()),
		Extra:     extra,
	}
	if k.Status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(k.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// FieldError is one entry of the errors list of a 422 validation problem.
type FieldError struct {
	Pointer string `json:"pointer"`
	Message string `json:"message"`
}

// WriteValidation answers 422 validation with the errors list.
func WriteValidation(w http.ResponseWriter, r *http.Request, errs []FieldError, extra map[string]any) {
	if extra == nil {
		extra = map[string]any{}
	}
	extra["errors"] = errs
	WriteProblem(w, r, Validation, "One or more fields failed validation.", extra)
}

// WriteJSON answers with a JSON body.
func WriteJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		WriteProblem(w, r, Internal, "", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// WriteJSONWithETag answers 200 with a JSON body and a strong ETag taken from
// the exact bytes sent (api.md section 1, Concurrency).
func WriteJSONWithETag(w http.ResponseWriter, r *http.Request, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		WriteProblem(w, r, Internal, "", nil)
		return
	}
	w.Header().Set("ETag", StrongETag(body))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}
