// Package db opens the PostgreSQL pool and holds the transaction helper.
// The schema comes from the commons repository (src/migrations), applied
// with cmd/migrate.
package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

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

// Open connects and checks the connection. Every session runs in IST
// (conduct.md, universal rule 1), whatever the server default is.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "Asia/Kolkata"
	cfg.ConnConfig.RuntimeParams["application_name"] = "commons-api"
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
	return MapError(tx.Commit(ctx))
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
	return err
}

// IsUniqueViolation reports a unique constraint violation (23505).
func IsUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// NotFound reports pgx.ErrNoRows.
func NotFound(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
