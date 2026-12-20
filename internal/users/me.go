// Package users holds the /users endpoints. Only GET /users/me exists so far.
package users

import (
	"net/http"

	"commons-api/internal/auth"
	"commons-api/internal/httpx"
)

// consentNotice is one entry of onboarding.consent_notices (api.md section 3).
type consentNotice struct {
	Purpose       string `json:"purpose"`
	Required      bool   `json:"required"`
	Language      string `json:"language"`
	NoticeVersion string `json:"notice_version"`
	NoticeSHA256  string `json:"notice_sha256"`
}

type onboardingJSON struct {
	Finished         bool            `json:"finished"`
	FinishedAt       *httpx.Time     `json:"finished_at"`
	EndsAt           httpx.Time      `json:"ends_at"`
	IdentityLockedAt *httpx.Time     `json:"identity_locked_at"`
	ConsentNotices   []consentNotice `json:"consent_notices"`
}

// meJSON is the User object of api.md section 3 (GET /users/me).
type meJSON struct {
	ID           string         `json:"id"`
	LegalName    *string        `json:"legal_name"`
	DisplayName  string         `json:"display_name"`
	DateOfBirth  *string        `json:"date_of_birth"`
	IsMinor      *bool          `json:"is_minor"`
	Email        string         `json:"email"`
	ApaarABCID   *string        `json:"apaar_abc_id"`
	ApaarLocksAt *httpx.Time    `json:"apaar_locks_at"`
	Status       string         `json:"status"`
	Onboarding   onboardingJSON `json:"onboarding"`
	Grants       []any          `json:"grants"`
	Notices      []any          `json:"notices"`
	Meta         map[string]any `json:"meta"`
	CreatedAt    httpx.Time     `json:"created_at"`
	UpdatedAt    httpx.Time     `json:"updated_at"`
}

// GetMe answers GET /users/me: the caller's profile. Wrap it in
// auth.RequireAuth. It returns a strong ETag, which a later PATCH /users/me
// must send back in If-Match.
//
// Not done yet: grants and notices come from the role_grant and notice tables,
// and onboarding.consent_notices comes from the platform setting
// consent_notices. They are empty lists until the database store exists.
func GetMe(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteProblem(w, r, httpx.Unauthenticated, "Sign in to call this endpoint.", nil)
		return
	}
	u := p.User
	meta := u.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	httpx.WriteJSONWithETag(w, r, meJSON{
		ID:           u.ID,
		LegalName:    u.LegalName,
		DisplayName:  u.DisplayName,
		DateOfBirth:  u.DateOfBirth,
		IsMinor:      u.IsMinor,
		Email:        u.Email,
		ApaarABCID:   u.ApaarABCID,
		ApaarLocksAt: httpx.TimePtr(u.ApaarLocksAt),
		Status:       string(u.Status),
		Onboarding: onboardingJSON{
			Finished:         u.OnboardingFinished(),
			FinishedAt:       httpx.TimePtr(u.Onboarding.FinishedAt),
			EndsAt:           httpx.NewTime(u.Onboarding.EndsAt),
			IdentityLockedAt: httpx.TimePtr(u.Onboarding.IdentityLockedAt),
			ConsentNotices:   []consentNotice{},
		},
		Grants:    []any{},
		Notices:   []any{},
		Meta:      meta,
		CreatedAt: httpx.NewTime(u.CreatedAt),
		UpdatedAt: httpx.NewTime(u.UpdatedAt),
	})
}
