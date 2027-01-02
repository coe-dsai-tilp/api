// Package identity holds the User (commons docs/data-model.md, User; the
// table is app_user) and its creation at first sign-in (docs/api.md, flow 1).
package identity

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Status values of a User.
const (
	Active         = "active"
	Suspended      = "suspended"
	ErasurePending = "erasure_pending"
	Erased         = "erased"
)

// User is one app_user row.
type User struct {
	ID                   string
	OIDCSubject          string
	LegalName            *string
	DisplayName          string
	DateOfBirth          *time.Time
	IsMinor              *bool
	GuardianEmail        *string
	Email                *string
	ApaarABCID           *string
	ApaarLocksAt         *time.Time
	IdentityLockedAt     *time.Time
	OnboardingEndsAt     time.Time
	OnboardingFinishedAt *time.Time
	Status               string
	Meta                 map[string]any
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// Onboarded is true once on-boarding has finished.
func (u *User) Onboarded() bool { return u.OnboardingFinishedAt != nil }

// IdentityWindowOpen is true while identity fields may still change: the
// on-boarding window is open and no lock has been set.
func (u *User) IdentityWindowOpen(now time.Time) bool {
	return u.IdentityLockedAt == nil && now.Before(u.OnboardingEndsAt)
}

const userColumns = `id, oidc_subject, legal_name, display_name, date_of_birth, is_minor,
	guardian_email, email, apaar_abc_id, apaar_locks_at, identity_locked_at,
	onboarding_ends_at, onboarding_finished_at, status, meta, created_at, updated_at`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	var meta []byte
	err := row.Scan(&u.ID, &u.OIDCSubject, &u.LegalName, &u.DisplayName, &u.DateOfBirth, &u.IsMinor,
		&u.GuardianEmail, &u.Email, &u.ApaarABCID, &u.ApaarLocksAt, &u.IdentityLockedAt,
		&u.OnboardingEndsAt, &u.OnboardingFinishedAt, &u.Status, &meta, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(meta, &u.Meta); err != nil || u.Meta == nil {
		u.Meta = map[string]any{}
	}
	return &u, nil
}

// BySubject finds the User for an OIDC subject. pgx.ErrNoRows if none.
func BySubject(ctx context.Context, q db.Q, sub string) (*User, error) {
	return scanUser(q.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE oidc_subject = $1`, sub))
}

// ByID finds a User by id. pgx.ErrNoRows if none.
func ByID(ctx context.Context, q db.Q, id string) (*User, error) {
	return scanUser(q.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = $1`, id))
}

// ReadableByID finds a User for a caller who holds user.read over them, through
// Core's read_user. pgx.ErrNoRows if there is none, or the caller may not. An
// erased User is also returned to a holder of user.read at an Org.
func ReadableByID(ctx context.Context, q db.Q, id string) (*User, error) {
	return scanUser(q.QueryRow(ctx, `SELECT `+userColumns+` FROM read_user($1)`, id))
}

// ForUpdate locks and reads a User inside a transaction.
func ForUpdate(ctx context.Context, tx pgx.Tx, id string) (*User, error) {
	return scanUser(tx.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = $1 FOR UPDATE`, id))
}

// NewUser is what sign-in knows about a User.
type NewUser struct {
	Subject     string
	Email       string
	DisplayName string
}

// ResolveAtSignIn finds the User for a verified OIDC subject, or makes them
// on their first authenticated call (flow 1, steps 1 and 2), through Core's
// resolve_user_at_sign_in. Making one means, in one transaction: the row,
// status active, onboarding_ends_at = now + onboarding_window; the
// run_auditor grant at platform scope; AuditEvents user.create and role.grant.
// The function does all of it, also when two first calls race.
//
// Email and DisplayName are used only for a new User. pgx.ErrNoRows means
// the User would be new and n.Email is empty. The caller must have verified
// the token: the database cannot.
func ResolveAtSignIn(ctx context.Context, q db.Q, n NewUser) (*User, error) {
	return scanUser(q.QueryRow(ctx, `
		SELECT `+userColumns+` FROM resolve_user_at_sign_in($1, $2, $3, nullif($4, '')::inet, nullif($5, ''))`,
		n.Subject, n.Email, n.DisplayName, web.ClientIP(ctx), web.RequestID(ctx)))
}
