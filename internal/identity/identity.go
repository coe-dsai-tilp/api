// Package identity holds the User model (docs/data-model.md, User) and the
// store the auth middleware needs. The in-memory store is a stand-in until the
// PostgreSQL store (pgx and sqlc over src/migrations) is written.
package identity

import (
	"context"
	"errors"
	"time"
)

// Status is the User status (data model, User).
type Status string

const (
	Active         Status = "active"
	Suspended      Status = "suspended"
	ErasurePending Status = "erasure_pending"
	Erased         Status = "erased"
)

// Claims are the OIDC claims the API reads from the access token
// (api.md section 2, Tokens).
type Claims struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	GivenName     string
	AuthTime      time.Time // zero when the token has no auth_time
}

// Onboarding is the on-boarding state of a User.
type Onboarding struct {
	FinishedAt       *time.Time
	EndsAt           time.Time
	IdentityLockedAt *time.Time
}

// User mirrors the User table. The table itself is app_user.
type User struct {
	ID           string
	OIDCSubject  string
	LegalName    *string
	DisplayName  string
	DateOfBirth  *string // YYYY-MM-DD
	IsMinor      *bool
	Email        string
	ApaarABCID   *string
	ApaarLocksAt *time.Time
	Status       Status
	Onboarding   Onboarding
	Meta         map[string]any
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// OnboardingFinished is true once on-boarding has a finish time.
func (u *User) OnboardingFinished() bool { return u.Onboarding.FinishedAt != nil }

// ErrNotFound means no User has this OIDC subject yet.
var ErrNotFound = errors.New("user not found")

// Store is what the auth middleware needs.
type Store interface {
	// BySubject returns the User for an OIDC subject, or ErrNotFound.
	BySubject(ctx context.Context, subject string) (*User, error)
	// Create makes the User row at first sign-in. The docs say the server makes
	// a default display name "when the User row is made", but not where that
	// happens. Doing it at first sign-in is an assumption.
	Create(ctx context.Context, c *Claims) (*User, error)
}
