package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/idempotency"
	"github.com/coe-dsai-tilp/api/internal/identity"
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

// A call that takes too long is ended, and its key can be used again.
func TestKeyIsReleasedAtTheLimit(t *testing.T) {
	e := setup(t)
	token := e.user("slow")
	e.onboard(token)
	id := e.userID(token)
	s := &idempotency.Store{Pool: e.pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Limit: 500 * time.Millisecond}
	h := s.Wrap(func(_ http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	})
	req := httptest.NewRequest("POST", "/slow", strings.NewReader("{}"))
	req.Header.Set("Idempotency-Key", "44444444-4444-4444-8444-444444444444")
	req = req.WithContext(auth.WithCaller(t.Context(), &auth.Principal{User: &identity.User{ID: id}}))
	done := make(chan error, 1)
	go func() { done <- h(httptest.NewRecorder(), req) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error at the limit")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call has no limit")
	}
	if n := e.scalar(`SELECT count(*)::text FROM idempotency_key WHERE user_id = $1`, id); n != "0" {
		t.Fatalf("keys = %s, want 0", n)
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
