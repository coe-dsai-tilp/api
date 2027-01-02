// Package db opens the PostgreSQL pool and holds the transaction helper.
// The schema comes from the commons repository (src/migrations), applied
// with cmd/migrate.
package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// Q is what both the pool and a transaction offer, so store functions can
// run inside or outside a transaction.
type Q interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// lockTimeout is how long a statement waits for a lock _(assumed)_. A call that
// waits holds a connection, so a few of them could use up the pool.
const lockTimeout = "5s"

// Open connects and checks the connection. Every session runs in IST
// (conduct.md, universal rule 1), whatever the server default is. A
// lock_timeout in url replaces ours.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "Asia/Kolkata"
	cfg.ConnConfig.RuntimeParams["application_name"] = "commons-api"
	if _, set := cfg.ConnConfig.RuntimeParams["lock_timeout"]; !set {
		cfg.ConnConfig.RuntimeParams["lock_timeout"] = lockTimeout
	}
	cfg.PrepareConn = setUserOnAcquire
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	return pool, nil
}

type userKey struct{}

// WithUser records the signed-in User's id in ctx. Every connection
// acquired with that ctx, for a transaction or a single query, gets it as
// commons.user_id, which rbac's row-level security reads through core_uid().
func WithUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userKey{}, userID)
}

// UserID returns the id WithUser recorded, or "" for an anonymous call.
func UserID(ctx context.Context) string {
	id, _ := ctx.Value(userKey{}).(string)
	return id
}

// setUserOnAcquire sets commons.user_id for the session on every acquire,
// to the caller's id or to "" (core_uid() reads "" as no User). Setting it
// every time means a pooled connection never keeps the previous caller's id.
func setUserOnAcquire(ctx context.Context, conn *pgx.Conn) (bool, error) {
	if _, err := conn.Exec(ctx, `SELECT pg_catalog.set_config('commons.user_id', $1, false)`, UserID(ctx)); err != nil {
		return false, err
	}
	return true, nil
}

// Tx runs fn in a transaction and commits if fn returns nil.
func Tx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return MapError(err)
	}
	err = tx.Commit(ctx)
	if saved, ok := ctx.Value(savedKey{}).(*atomic.Bool); ok && !notSaved(err) {
		saved.Store(true)
	}
	return MapError(err)
}

type savedKey struct{}

// TrackSaved returns a ctx in which Tx records that it saved something, for
// Saved to report.
func TrackSaved(ctx context.Context) context.Context {
	return context.WithValue(ctx, savedKey{}, new(atomic.Bool))
}

// Saved reports whether a Tx with this ctx has committed, or may have: when the
// connection is lost during a commit, nobody can tell. The ctx must come from
// TrackSaved.
func Saved(ctx context.Context) bool {
	saved, ok := ctx.Value(savedKey{}).(*atomic.Bool)
	return ok && saved.Load()
}

// notSaved reports whether err, from a commit, means that nothing was saved: the
// database refused it, or it was never sent.
func notSaved(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		// FATAL ends the connection, and does not say how the commit went.
		return pe.SeverityUnlocalized == "ERROR"
	}
	return errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err)
}

// MapError turns the database's own refusals into problem types. The
// migrations raise 'identity-locked' with SQLSTATE 23514 from the app_user
// triggers. Other errors pass through unchanged.
func MapError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23514" && strings.Contains(pe.Message, "identity-locked") {
		return web.Problem(web.IdentityLocked, "Identity fields are locked. Only an audited identity correction can change them now.")
	}
	if errors.As(err, &pe) && pe.Code == "23514" && strings.Contains(pe.Message, "item ids in use") {
		ids := []string{}
		for _, id := range strings.Split(pe.Detail, ",") {
			if id != "" {
				ids = append(ids, id)
			}
		}
		return web.Problem(web.ItemIDsInUse, "This revision removes item ids already referenced by progress or attempts.").With("item_ids", ids)
	}
	if p := mapRaised(err); p != nil {
		return p
	}
	return err
}

// IsUniqueViolation reports a unique constraint violation (23505).
func IsUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// NotFound reports pgx.ErrNoRows.
func NotFound(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
