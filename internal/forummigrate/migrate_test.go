package forummigrate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestValidateDirRefusesCoreAndSearch(t *testing.T) {
	bad := []string{
		"../pgdb/src/core/migrations",
		`G:\project\pgdb\src\search\migrations`,
		"src/core/migrations",
		"src/search/migrations",
	}
	for _, d := range bad {
		if err := ValidateDir(d); err == nil {
			t.Fatalf("expected error for forbidden dir %q", d)
		}
	}
	for _, d := range []string{"forum/migrations", "../api/forum/migrations"} {
		if err := ValidateDir(d); err != nil {
			t.Fatalf("unexpected error for %q: %v", d, err)
		}
	}
}

func TestParseAndLoadRepoForumMigrations(t *testing.T) {
	// Parse checks.
	if _, err := Parse("-- migrate:up\nSELECT 1;\n"); err == nil {
		t.Fatal("expected error when migrate:down is missing")
	}
	m, err := Parse("-- migrate:up transaction:false\r\nSELECT 1;\r\n-- migrate:down\r\nSELECT 2;\r\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if m.UpTx || !m.DownTx {
		t.Fatalf("expected UpTx=false DownTx=true, got %v %v", m.UpTx, m.DownTx)
	}

	// Load check uses a temporary directory so this repo carries no duplicate copy of pgdb's migrations.
	tmp := t.TempDir()
	for _, name := range []string{"20261227100000_a.sql", "20261227100100_b.sql"} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte("-- migrate:up\nSELECT 1;\n-- migrate:down\nSELECT 1;\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	migs, err := Load(tmp)
	if err != nil {
		t.Fatalf("Load(%s): %v", tmp, err)
	}
	if len(migs) != 2 {
		t.Fatalf("expected 2 migrations, got %d", len(migs))
	}
	if migs[0].Version >= migs[1].Version {
		t.Fatalf("migrations not strictly ordered: %s >= %s", migs[0].Version, migs[1].Version)
	}
	if err := ValidateDir(filepath.Join("..", "pgdb", "src", "forum", "migrations")); err != nil {
		t.Fatalf("forum migrations dir must be allowed: %v", err)
	}
}

// TestMigrationsAndRLSLive runs the full up -> status -> down all -> up again
// cycle and validates RLS, trigger rules, and least-privilege grants against
// pgdb/src/forum/migrations when FORUM_TEST_DATABASE_URL is set.
func TestMigrationsAndRLSLive(t *testing.T) {
	dsn := os.Getenv("FORUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "pgdb", "src", "forum", "migrations")
	}
	migs, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	if _, err := Up(ctx, conn, migs); err != nil {
		t.Fatalf("initial Up: %v", err)
	}
	entries, err := Status(ctx, conn, migs)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	for _, e := range entries {
		if !e.Applied || e.Drift {
			t.Fatalf("unexpected status entry: %+v", e)
		}
	}
	if _, err := DownAll(ctx, conn, migs); err != nil {
		t.Fatalf("DownAll: %v", err)
	}
	if _, err := Up(ctx, conn, migs); err != nil {
		t.Fatalf("reapply Up: %v", err)
	}

	const (
		learnerA = "11111111-1111-4111-8111-111111111111"
		learnerB = "22222222-2222-4222-8222-222222222222"
		modID    = "33333333-3333-4333-8333-333333333333"
		runID    = "44444444-4444-4444-8444-444444444444"
		courseID = "55555555-5555-4555-8555-555555555555"
		orgID    = "66666666-6666-4666-8666-666666666666"
		missing  = "99999999-9999-4999-8999-999999999999"
	)

	asRole := func(role, uid string, grants []map[string]any, fn func(pgx.Tx) error) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
			return err
		}
		gb, _ := json.Marshal(grants)
		if _, err := tx.Exec(ctx, `SELECT set_config('forum.user_id', $1, true), set_config('forum.grants', $2, true)`, uid, string(gb)); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	// 1. Learner A creates a private grievance and a discussion.
	var grvID, discID string
	learnerAGrants := []map[string]any{
		{"permission": "post.read", "scope_type": "run", "scope_id": runID},
		{"permission": "post.create", "scope_type": "run", "scope_id": runID},
	}
	if err := asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO thread(type, author_id, title, body) VALUES ('grievance', $1::uuid, 'Private', 'Help') RETURNING id::text`, learnerA).Scan(&grvID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO thread(type, run_id, course_id, org_id, author_id, title, body) VALUES ('discussion', $1::uuid, $2::uuid, $3::uuid, $4::uuid, 'Public', 'Hi') RETURNING id::text`, runID, courseID, orgID, learnerA).Scan(&discID)
	}); err != nil {
		t.Fatalf("learnerA inserts: %v", err)
	}

	// 2. Learner B cannot see A's private grievance, and unset context sees nothing.
	if err := asRole("forum_app", learnerB, learnerAGrants, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM thread WHERE id = $1::uuid`, grvID).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("private grievance leaked to learner B")
		}
		return nil
	}); err != nil {
		t.Fatalf("learnerB read: %v", err)
	}
	if err := asRole("forum_app", "", nil, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM thread`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("anonymous caller saw %d threads", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("anon read: %v", err)
	}

	// 3. post_report targeting a missing/invisible post raises 23514 target-not-found.
	err = asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO thread(type, run_id, course_id, org_id, reason, target_thread_id, author_id, title, body) VALUES ('post_report', $1::uuid, $2::uuid, $3::uuid, 'abuse', $4::uuid, $5::uuid, 'Bad', 'Report')`, runID, courseID, orgID, missing, learnerA)
		return err
	})
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" || !strings.Contains(pe.Message, "target-not-found") {
		t.Fatalf("expected 23514 target-not-found for missing post_report target, got %v", err)
	}

	// 4. Internal reply hidden from learner A; learner A cannot change reply.status.
	var pubReplyID, intReplyID string
	modGrants := []map[string]any{
		{"permission": "post.read", "scope_type": "run", "scope_id": runID},
		{"permission": "post.moderate", "scope_type": "run", "scope_id": runID},
		{"permission": "grievance.handle", "scope_type": "platform", "scope_id": nil},
	}
	if err := asRole("forum_app", modID, modGrants, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO reply(thread_id, author_id, internal, body) VALUES ($1::uuid, $2::uuid, true, 'secret') RETURNING id::text`, grvID, modID).Scan(&intReplyID)
	}); err != nil {
		t.Fatalf("mod internal reply: %v", err)
	}
	if err := asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM reply WHERE id = $1::uuid`, intReplyID).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("internal reply leaked to learner A")
		}
		return tx.QueryRow(ctx, `INSERT INTO reply(thread_id, author_id, internal, body) VALUES ($1::uuid, $2::uuid, false, 'mine') RETURNING id::text`, discID, learnerA).Scan(&pubReplyID)
	}); err != nil {
		t.Fatalf("learnerA reply check: %v", err)
	}
	err = asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE reply SET status = 'hidden' WHERE id = $1::uuid`, pubReplyID)
		return err
	})
	if !errors.As(err, &pe) || pe.Code != "42501" || !strings.Contains(pe.Message, "forbidden") {
		t.Fatalf("expected 42501 forbidden when non-handler updates reply.status, got %v", err)
	}

	// 5. Least privilege: forum_app cannot read outbox or call forum_erase_user with a caller set.
	if err := asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT id FROM outbox LIMIT 1`)
		return err
	}); err == nil {
		t.Fatal("forum_app must not SELECT from outbox")
	}
	if err := asRole("forum_app", learnerA, learnerAGrants, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT forum_erase_user($1::uuid)`, learnerA)
		return err
	}); err == nil {
		t.Fatal("forum_app must not execute forum_erase_user with forum.user_id set")
	}

	// 6. Worker role can read outbox and erase user with no caller set.
	if err := asRole("forum_worker", "", nil, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			t.Fatal("expected trigger-written outbox rows visible to forum_worker")
		}
		_, err := tx.Exec(ctx, `SELECT forum_erase_user($1::uuid)`, learnerA)
		return err
	}); err != nil {
		t.Fatalf("forum_worker checks failed: %v", err)
	}
}
