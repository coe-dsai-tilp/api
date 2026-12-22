// Package users serves /users/me and its sub-resources
// (commons docs/api.md section 5.1).
package users

import (
	"context"
	"time"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
)

// The User object of api.md section 3.
type userJSON struct {
	ID            string         `json:"id"`
	LegalName     *string        `json:"legal_name"`
	DisplayName   string         `json:"display_name"`
	DateOfBirth   *string        `json:"date_of_birth"`
	IsMinor       *bool          `json:"is_minor"`
	GuardianEmail *string        `json:"guardian_email"`
	Email         *string        `json:"email"`
	ApaarABCID    *string        `json:"apaar_abc_id"`
	ApaarLocksAt  ist.Time       `json:"apaar_locks_at"`
	Status        string         `json:"status"`
	Onboarding    onboardingJSON `json:"onboarding"`
	Grants        []grantJSON    `json:"grants"`
	Notices       []noticeJSON   `json:"notices,omitzero"`
	Meta          map[string]any `json:"meta"`
	CreatedAt     ist.Time       `json:"created_at"`
	UpdatedAt     ist.Time       `json:"updated_at"`
}

type onboardingJSON struct {
	Finished         bool                     `json:"finished"`
	FinishedAt       ist.Time                 `json:"finished_at"`
	EndsAt           ist.Time                 `json:"ends_at"`
	IdentityLockedAt ist.Time                 `json:"identity_locked_at"`
	ConsentNotices   []settings.ConsentNotice `json:"consent_notices,omitzero"`
}

type scopeJSON struct {
	Type  string  `json:"type"`
	ID    *string `json:"id"`
	Short *string `json:"short"`
}

type grantJSON struct {
	ID        string    `json:"id"`
	Role      string    `json:"role"`
	Scope     scopeJSON `json:"scope"`
	ValidFrom ist.Time  `json:"valid_from"`
	ValidTo   ist.Time  `json:"valid_to"`
}

type noticeJSON struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	CreatedAt ist.Time `json:"created_at"`
	ReadAt    ist.Time `json:"read_at"`
}

func dateString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(ist.DateLayout)
	return &s
}

// activeGrants lists the User's grants valid now, with the scope's short
// form: ccc-rrr for a Run, the slug for a Course, null otherwise.
func activeGrants(ctx context.Context, q db.Q, userID string) ([]grantJSON, error) {
	rows, err := q.Query(ctx, `
		SELECT g.id, r.name, g.scope_type, g.scope_id::text, g.valid_from, g.valid_to,
		       CASE g.scope_type
		         WHEN 'run' THEN (SELECT c.code || '-' || ru.code FROM run ru JOIN course c ON c.id = ru.course_id WHERE ru.id = g.scope_id)
		         WHEN 'course' THEN (SELECT slug FROM course WHERE id = g.scope_id)
		       END
		  FROM role_grant g JOIN role r ON r.id = g.role_id
		 WHERE g.user_id = $1 AND g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to)
		 ORDER BY g.valid_from, g.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []grantJSON{}
	for rows.Next() {
		var g grantJSON
		var from time.Time
		var to *time.Time
		if err := rows.Scan(&g.ID, &g.Role, &g.Scope.Type, &g.Scope.ID, &from, &to, &g.Scope.Short); err != nil {
			return nil, err
		}
		g.ValidFrom, g.ValidTo = ist.Of(from), ist.OfPtr(to)
		out = append(out, g)
	}
	return out, rows.Err()
}

// unreadNotices lists unread Notices, newest first, at most 20 _(assumed)_.
func unreadNotices(ctx context.Context, q db.Q, userID string) ([]noticeJSON, error) {
	rows, err := q.Query(ctx, `
		SELECT id, kind, text, created_at, read_at FROM notice
		 WHERE user_id = $1 AND read_at IS NULL
		 ORDER BY created_at DESC, id DESC LIMIT 20`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []noticeJSON{}
	for rows.Next() {
		var n noticeJSON
		var created time.Time
		var read *time.Time
		if err := rows.Scan(&n.ID, &n.Kind, &n.Text, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt, n.ReadAt = ist.Of(created), ist.OfPtr(read)
		out = append(out, n)
	}
	return out, rows.Err()
}

// render builds the caller's own User object.
func render(ctx context.Context, q db.Q, u *identity.User) (*userJSON, error) {
	grants, err := activeGrants(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	notices, err := unreadNotices(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	cn, err := settings.ConsentNotices(ctx, q)
	if err != nil {
		return nil, err
	}
	return &userJSON{
		ID:            u.ID,
		LegalName:     u.LegalName,
		DisplayName:   u.DisplayName,
		DateOfBirth:   dateString(u.DateOfBirth),
		IsMinor:       u.IsMinor,
		GuardianEmail: u.GuardianEmail,
		Email:         u.Email,
		ApaarABCID:    u.ApaarABCID,
		ApaarLocksAt:  ist.OfPtr(u.ApaarLocksAt),
		Status:        u.Status,
		Onboarding: onboardingJSON{
			Finished:         u.Onboarded(),
			FinishedAt:       ist.OfPtr(u.OnboardingFinishedAt),
			EndsAt:           ist.Of(u.OnboardingEndsAt),
			IdentityLockedAt: ist.OfPtr(u.IdentityLockedAt),
			ConsentNotices:   cn,
		},
		Grants:    grants,
		Notices:   notices,
		Meta:      u.Meta,
		CreatedAt: ist.Of(u.CreatedAt),
		UpdatedAt: ist.Of(u.UpdatedAt),
	}, nil
}
