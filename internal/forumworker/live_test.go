package forumworker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/forum"
	"github.com/coe-dsai-tilp/api/internal/forummigrate"
)

// TestLive runs the worker on the forum database of pgdb, with messages that its
// triggers write. FORUM_WORKER_TEST_DATABASE_URL is the owner of an empty database.
// The migrations are those of FORUM_MIGRATIONS_DIR, by default pgdb next to this repo.
func TestLive(t *testing.T) {
	dsn := os.Getenv("FORUM_WORKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("FORUM_WORKER_TEST_DATABASE_URL is not set")
	}
	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "..", "pgdb", "src", "forum", "migrations")
	}
	ctx := t.Context()
	migs, err := forummigrate.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	if _, err := forummigrate.Up(ctx, owner, migs); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	want := func(what, sql, want string) {
		t.Helper()
		var got string
		if err := owner.QueryRow(ctx, sql).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %q, %v, want %q", what, got, err, want)
		}
	}
	exec(`DELETE FROM outbox`)

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE forum_worker`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &PGDB{Pool: pool}

	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	ann, officer, other, excluded := id(1), id(2), id(3), id(4)
	core := &fakeCore{err: forum.ErrCoreUnavailable}
	store := &fakeStore{}
	w := &Worker{DB: db, Core: core, Holders: core, Storage: store, Cfg: DefaultConfig(), Log: quiet}
	pass := func(n int) {
		t.Helper()
		if got, err := w.ProcessOnce(ctx); got != n || err != nil {
			t.Fatalf("handled %d, %v, want %d", got, err, n)
		}
	}
	due := func() { t.Helper(); exec(`UPDATE outbox SET next_attempt_at = now()`) }

	// A grievance: a receipt for Ann, and a message for everyone who handles them.
	if err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT set_config('forum.user_id', '`+ann+`', true), set_config('forum.grants', '[]', true)`)
		if err == nil {
			_, err = tx.Exec(ctx, `SET LOCAL ROLE forum_app`)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO thread (type, author_id, title, body, run_id, course_id, org_id) VALUES ('grievance', $1, 'T', 'B', $2, $3, $4)`,
				ann, id(11), id(21), id(31))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const state = `SELECT count(*) || ' rows, ' || count(sent_at) || ' sent, ' || count(failed_at) || ' failed' FROM outbox`

	// While Core is away nothing is lost, and nothing is tried again at once.
	pass(2)
	pass(0)
	want("Core away", state, "2 rows, 0 sent, 0 failed")
	want("errors", `SELECT count(last_error)::text FROM outbox`, "2")

	// Then the receipt goes, and the other waits while nobody handles grievances.
	core.err = nil
	due()
	pass(2)
	want("no holder", state, "2 rows, 1 sent, 0 failed")
	core.holders = []string{ann, officer, other, excluded}
	exec(`UPDATE outbox SET payload = payload || jsonb_build_object('excluded_id', $1::text) WHERE user_id IS NULL`, excluded)

	// Two workers have the same message: one set of rows is left.
	// ann is the thread author and must be excluded from the handler broadcast too.
	due()
	first, err := db.Take(ctx, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("took %v, %v", first, err)
	}
	due()
	pass(1)
	if won, err := db.FanOut(ctx, first[0], []string{officer, other}); won || err != nil {
		t.Fatalf("the late worker: %v, %v", won, err)
	}
	pass(2)
	want("all sent", state, "4 rows, 4 sent, 0 failed")
	var to []string
	keys := map[string]bool{}
	for _, s := range core.sent {
		keys[s[0]] = true
		to = append(to, s[1])
		if !strings.HasPrefix(s[2], "GRV-") {
			t.Errorf("ref = %s", s[2])
		}
	}
	if len(keys) != 3 || len(to) != 3 || to[0] != ann || to[1] == to[2] || to[1] == excluded || to[2] == excluded {
		t.Fatalf("sent %v", core.sent)
	}

	// Given up: at once if no try is of use, after ten tries, and if no try ever ends.
	exec(`DELETE FROM outbox`)
	exec(`INSERT INTO outbox (kind, user_id, ref, attempts) VALUES ('thread.reply', $1, 'DIS-1', 0), ('thread.reply', $1, 'DIS-2', 9), ('thread.reply', $1, 'DIS-3', 10)`, ann)
	core.err = forum.ErrCoreUnavailable
	pass(3)
	want("given up", `SELECT string_agg(ref, ' ' ORDER BY ref) FROM outbox WHERE failed_at IS NOT NULL`, "DIS-2 DIS-3")
	core.err = forum.ErrCoreUserErased
	due()
	pass(1)
	want("erased", `SELECT count(failed_at)::text FROM outbox`, "3")

	exec(`INSERT INTO outbox (kind, payload) VALUES ('attachment.purge', '{"storage_key": "k1"}')`)
	pass(1)
	if len(store.deleted) != 1 || store.deleted[0] != "k1" {
		t.Fatalf("deleted %v", store.deleted)
	}
	exec(`UPDATE outbox SET sent_at = now() - interval '31 days' WHERE sent_at IS NOT NULL`)
	if n, err := db.Cleanup(ctx); n != 0 || err != nil {
		t.Fatalf("clean-up: %d, %v", n, err)
	}
	want("old messages", state, "3 rows, 0 sent, 3 failed")
}
