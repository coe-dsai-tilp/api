package server

import (
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// A Run whose dates have come is moved by the worker, once, and the API shows
// it. One whose dates have not come stays. It needs Core's move_due_runs.
func TestWorkerMovesDueRuns(t *testing.T) {
	e := setup(t)
	_, open, later, _ := e.fixtures()
	pool := e.pool
	// As with TEST_APP_DATABASE_URL: a login that is only a member of commons_worker.
	if u := os.Getenv("TEST_WORKER_DATABASE_URL"); u != "" {
		var err error
		if pool, err = db.Open(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	move := func() int {
		t.Helper()
		n, err := worker.MoveDueRuns(t.Context(), pool, log)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	status := func(run string) any {
		t.Helper()
		r := e.do("GET", "/runs/"+run, "", "", "")
		e.expect(r, 200, "")
		return r.body["status"]
	}
	id := e.scalar(`SELECT ru.id::text FROM run ru JOIN course c ON c.id = ru.course_id WHERE c.code || '-' || ru.code = $1`, open)

	move() // what other tests left
	if s := status(open); s != "enrolling" {
		t.Fatalf("status = %v before its start, want enrolling", s)
	}
	e.exec(`UPDATE run SET starts_at = now() - interval '1 minute' WHERE id = $1`, id)
	if n := move(); n != 1 {
		t.Fatalf("moved = %d, want 1", n)
	}
	if s := status(open); s != "running" {
		t.Fatalf("status = %v, want running", s)
	}
	if s := status(later); s != "scheduled" {
		t.Fatalf("status = %v, want scheduled", s)
	}
	if n := move(); n != 0 {
		t.Fatalf("moved = %d again, want 0", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_event WHERE action = 'run.move' AND object_id = $1 AND actor_user_id IS NULL`, id); n != "1" {
		t.Fatalf("events = %s, want 1", n)
	}

	// More than one batch, in one call.
	e.exec(`INSERT INTO run (course_id, org_id, code, name, status, enrol_opens_at, starts_at)
		SELECT course_id, org_id, lpad(to_hex(i), 3, '0'), 'Many', 'scheduled', now() - interval '2 days', now() - interval '1 day'
		  FROM run, generate_series(256, 505) i WHERE id = $1`, id)
	if n := move(); n != 250 {
		t.Fatalf("moved = %d, want 250", n)
	}
}
