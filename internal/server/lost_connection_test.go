package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/idempotency"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// A POST whose connection drops goes on. A retry with the same Idempotency-Key
// gets its response, and does not make a second Run.
func TestRetryAfterLostConnection(t *testing.T) {
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	author := e.user("lost")
	e.grant(e.onboard(author), "author", "course", courseID)
	path, body, key := "/courses/"+slug+"/runs", `{"name": "Lost"}`, "33333333-3333-4333-8333-333333333333"

	// The lock on the Course stops the call in the middle of its work.
	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var pid int
	if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM course WHERE id = $1 FOR UPDATE`, courseID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ctx, drop := context.WithCancel(t.Context())
	defer drop()
	req, _ := http.NewRequestWithContext(ctx, "POST", e.srv.URL+"/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+author)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	gone := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
		gone <- err
	}()
	until(t, "the call waits for the lock", func() bool {
		return e.scalar(`SELECT count(*)::text FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) != "0"
	})
	drop()
	if err := <-gone; err == nil {
		t.Fatal("the call ended before the connection dropped")
	}
	time.Sleep(300 * time.Millisecond) // the server sees that the client is gone
	retry := func() resp {
		return e.do("POST", path, author, "application/json", body, "Idempotency-Key", key)
	}
	e.expect(retry(), 409, "idempotency-in-progress")
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	var r resp
	until(t, "the retry gets the response", func() bool {
		r = retry()
		return r.status != 409
	})
	e.expect(r, 201, "")
	if n := e.scalar(`SELECT count(*)::text FROM run WHERE course_id = $1 AND name = 'Lost'`, courseID); n != "1" {
		t.Fatalf("runs = %s, want 1", n)
	}
}

// keyed returns a function that sends a call with a key, always the same, to h
// as a new User, and the id of that User.
func (e *env) keyed(s *idempotency.Store, h web.HandlerFunc) (call func() error, user string) {
	token := e.user("keyed")
	e.onboard(token)
	user = e.userID(token)
	wrapped := s.Wrap(h)
	return func() error {
		req := httptest.NewRequest("POST", "/keyed", strings.NewReader("{}"))
		req.Header.Set("Idempotency-Key", "44444444-4444-4444-8444-444444444444")
		req = req.WithContext(auth.WithCaller(e.t.Context(), &auth.Principal{User: &identity.User{ID: user}}))
		return wrapped(httptest.NewRecorder(), req)
	}, user
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// A call that ends at the limit may have saved its work. So a retry does not
// run it again. One that fails before that is run again.
func TestCallThatEndsAtTheLimit(t *testing.T) {
	e := setup(t)
	runs, slow := 0, false
	call, _ := e.keyed(&idempotency.Store{Pool: e.pool, Log: quiet(), Limit: 2 * time.Second}, func(_ http.ResponseWriter, r *http.Request) error {
		runs++
		if !slow {
			return errors.New("failed at once")
		}
		<-r.Context().Done()
		return r.Context().Err()
	})
	for want := 1; want <= 2; want++ {
		if err := call(); err == nil || runs != want {
			t.Fatalf("runs = %d, err = %v, want %d and an error", runs, err, want)
		}
	}
	slow = true
	if err := call(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the limit", err)
	}
	var p *web.Error
	if err := call(); !errors.As(err, &p) || p.Kind != web.IdempotencyInProgress {
		t.Fatalf("retry = %v, want idempotency-in-progress", err)
	}
	if runs != 3 {
		t.Fatalf("runs = %d, want 3", runs)
	}
}

// The Run is saved, and then the call fails while it reads the Run back for the
// response. A retry does not make a second Run.
func TestCallThatFailsAfterSaving(t *testing.T) {
	t.Parallel()
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	author := e.user("saved")
	e.grant(e.onboard(author), "author", "course", courseID)
	create := func() resp {
		return e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Saved"}`,
			"Idempotency-Key", "66666666-6666-4666-8666-666666666666")
	}
	runs := func() string {
		return e.scalar(`SELECT count(*)::text FROM run WHERE course_id = $1 AND name = 'Saved'`, courseID)
	}

	// The lock on the Course holds the call until platform_setting is locked.
	course, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = course.Rollback(context.Background()) }()
	var pid int
	if err := course.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM course WHERE id = $1 FOR UPDATE`, courseID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	first := make(chan resp, 1)
	go func() { first <- create() }()
	until(t, "the call waits for the Course", func() bool {
		return e.scalar(`SELECT count(*)::text FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) != "0"
	})
	settings, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = settings.Rollback(context.Background()) }()
	if _, err := settings.Exec(t.Context(), `LOCK TABLE platform_setting IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	if err := course.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.expect(<-first, 500, "internal")
	if n := runs(); n != "1" {
		t.Fatalf("runs after the failure = %s, want 1", n)
	}
	if err := settings.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.expect(create(), 409, "idempotency-in-progress")
	if n := runs(); n != "1" {
		t.Fatalf("runs after the retry = %s, want 1", n)
	}
}

// lossyConn loses the answer to a commit, after the database has given it.
type lossyConn struct {
	net.Conn
	lose atomic.Bool
}

func (c *lossyConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("commit")) {
		c.lose.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *lossyConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && c.lose.Load() {
		_ = c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

// When the connection is lost during a commit, the work may be saved, so a retry
// does not run the call again. When the database refuses the commit, it does.
func TestCallWhoseCommitFails(t *testing.T) {
	t.Parallel()
	e := setup(t)
	if _, err := e.pool.Exec(t.Context(), `CREATE TABLE lossy_test (n int UNIQUE DEFERRABLE INITIALLY DEFERRED)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DROP TABLE lossy_test`) })
	cfg := e.pool.Config()
	cfg.ConnConfig.TLSConfig, cfg.ConnConfig.Fallbacks = nil, nil
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lossyConn{Conn: c}, nil
	}
	lossy, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer lossy.Close()

	runs, pool, insert := 0, e.pool, `INSERT INTO lossy_test VALUES (1), (1)`
	call, _ := e.keyed(&idempotency.Store{Pool: e.pool, Log: quiet()}, func(_ http.ResponseWriter, r *http.Request) error {
		runs++
		return db.Tx(r.Context(), pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(r.Context(), insert)
			return err
		})
	})
	for want := 1; want <= 2; want++ {
		if err := call(); !db.IsUniqueViolation(err) || runs != want {
			t.Fatalf("refused commit: runs = %d, err = %v, want %d", runs, err, want)
		}
	}
	pool, insert = lossy, `INSERT INTO lossy_test VALUES (2)`
	if err := call(); err == nil {
		t.Fatal("no error for a lost commit")
	}
	if n := e.scalar(`SELECT count(*)::text FROM lossy_test`); n != "1" {
		t.Fatalf("rows = %s, want 1: the commit was not saved", n)
	}
	var p *web.Error
	if err := call(); !errors.As(err, &p) || p.Kind != web.IdempotencyInProgress || runs != 3 {
		t.Fatalf("retry: runs = %d, err = %v, want 3 and idempotency-in-progress", runs, err)
	}
}

// The response is stored although no connection is free for some seconds.
func TestResponseIsStoredWhenThePoolIsBusy(t *testing.T) {
	t.Parallel()
	e := setup(t)
	cfg := e.pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	runs := 0
	call, user := e.keyed(&idempotency.Store{Pool: pool, Log: quiet()}, func(w http.ResponseWriter, _ *http.Request) error {
		runs++
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			return err
		}
		time.AfterFunc(6*time.Second, conn.Release)
		return web.WriteJSON(w, http.StatusOK, map[string]int{"run": runs})
	})
	if err := call(); err != nil {
		t.Fatal(err)
	}
	if s := e.scalar(`SELECT coalesce(response_status, 0)::text FROM idempotency_key WHERE user_id = $1`, user); s != "200" {
		t.Fatalf("stored status = %s, want 200", s)
	}
	if err := call(); err != nil || runs != 1 {
		t.Fatalf("retry: runs = %d, err = %v", runs, err)
	}
}

// A call does not wait for a lock for long, and a retry can then do the work.
func TestCallThatWaitsForALock(t *testing.T) {
	t.Parallel()
	e := setup(t)
	slug, _, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	author := e.user("waits")
	e.grant(e.onboard(author), "author", "course", courseID)
	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM course WHERE id = $1 FOR UPDATE`, courseID); err != nil {
		t.Fatal(err)
	}
	create := func() resp {
		return e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Waits"}`,
			"Idempotency-Key", "55555555-5555-4555-8555-555555555555")
	}
	start := time.Now()
	e.expect(create(), 500, "internal")
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("waited %v for the lock", d)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.expect(create(), 201, "")
	if n := e.scalar(`SELECT count(*)::text FROM run WHERE course_id = $1 AND name = 'Waits'`, courseID); n != "1" {
		t.Fatalf("runs = %s, want 1", n)
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in time: %s", what)
		}
	}
}
