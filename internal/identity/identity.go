// Package identity holds the User (commons docs/data-model.md, User; the
// table is app_user) and its creation at first sign-in (docs/api.md, flow 1).
package identity

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/db"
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

// ForUpdate locks and reads a User inside a transaction.
func ForUpdate(ctx context.Context, tx pgx.Tx, id string) (*User, error) {
	return scanUser(tx.QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = $1 FOR UPDATE`, id))
}

// NewUser is what first sign-in knows about a User.
type NewUser struct {
	Subject     string
	Email       string
	DisplayName string
}

// CreateAtFirstSignIn makes the User on their first authenticated call
// (flow 1, steps 1 and 2), in one transaction:
//   - the row, status active, onboarding_ends_at = now + onboarding_window;
//   - the run_auditor grant at platform scope, granted_by null (system);
//   - AuditEvents user.create and role.grant.
//
// Two first calls may race. The loser finds the winner's row and returns it.
func CreateAtFirstSignIn(ctx context.Context, pool *pgxpool.Pool, n NewUser) (*User, error) {
	var u *User
	err := db.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		u, err = scanUser(tx.QueryRow(ctx, `
			INSERT INTO app_user (oidc_subject, email, display_name, onboarding_ends_at)
			VALUES ($1, $2, $3, now() + coalesce(
			  (SELECT (value #>> '{}')::interval FROM platform_setting WHERE key = 'onboarding_window'),
			  interval 'P7D'))
			ON CONFLICT (oidc_subject) DO NOTHING
			RETURNING `+userColumns, n.Subject, n.Email, n.DisplayName))
		if db.NotFound(err) {
			return errLostRace
		}
		if err != nil {
			return err
		}

		var grantID string
		err = tx.QueryRow(ctx, `
			INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, granted_by)
			SELECT $1, id, 'platform', NULL, NULL FROM role WHERE name = 'run_auditor'
			RETURNING id`, u.ID).Scan(&grantID)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: u.ID, Action: "user.create", ObjectType: "user", ObjectID: u.ID,
		}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Action: "role.grant", ObjectType: "role_grant", ObjectID: grantID,
			Detail: map[string]any{"role": "run_auditor", "scope_type": "platform", "user": u.ID},
		})
	})
	if err == errLostRace {
		return BySubject(ctx, pool, n.Subject)
	}
	return u, err
}

type raceError struct{}

func (raceError) Error() string { return "user created concurrently" }

var errLostRace error = raceError{}
