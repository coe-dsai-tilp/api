package server

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// workerPool is the database as the worker sees it. As with TEST_APP_DATABASE_URL,
// it may be a login that is only a member of commons_worker.
func (e *env) workerPool() *pgxpool.Pool {
	e.t.Helper()
	u := os.Getenv("TEST_WORKER_DATABASE_URL")
	if u == "" {
		return e.pool
	}
	pool, err := db.Open(e.t.Context(), u)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(pool.Close)
	return pool
}

// A Run whose dates have come is moved by the worker, once, and the API shows
// it. One whose dates have not come stays. It needs Core's move_due_runs.
func TestWorkerMovesDueRuns(t *testing.T) {
	e := setup(t)
	_, open, later, _ := e.fixtures()
	pool := e.workerPool()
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

// After a learner's end date the worker sets their Enrolment to removed, once. One
// who completed the Run, or has another learner grant now or later, keeps theirs.
// It needs Core's end_lapsed_enrolments.
func TestWorkerEndsLapsedEnrolments(t *testing.T) {
	e := setup(t)
	pool := e.workerPool()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	end := func() int {
		t.Helper()
		n, err := worker.EndLapsedEnrolments(t.Context(), pool, log)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	end() // what other tests left

	lapsed, short, id := e.learner("lapsed")
	run := e.scalar(`SELECT run_id::text FROM enrolment WHERE id = $1`, id)
	e.exec(`UPDATE run SET capacity = NULL WHERE id = $1`, run)
	enrol := func(name string) (token, enrolment string) {
		t.Helper()
		token = e.user(name)
		e.onboard(token)
		r := e.do("POST", "/runs/"+short+"/enrolments", token, "", "")
		e.expect(r, 201, "")
		return token, r.body["id"].(string)
	}
	finished, finishedID := enrol("finished")
	e.expect(e.do("POST", "/enrolments/"+finishedID+"/complete", finished, "application/json", `{}`), 200, "")
	_, nowID := enrol("now")
	_, laterID := enrol("later")
	_, openID := enrol("open")

	// The end date of all but the last passes. Two have another grant.
	e.exec(`UPDATE role_grant SET valid_to = now()
		WHERE scope_id = $1 AND user_id IN (SELECT user_id FROM enrolment WHERE run_id = $1 AND id <> $2)`, run, openID)
	for enrolment, from := range map[string]string{nowID: "0", laterID: "1 day"} {
		e.exec(`INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, valid_from)
			SELECT n.user_id, r.id, 'run', n.run_id, now() + $2::text::interval
			  FROM enrolment n, role r WHERE n.id = $1 AND r.name = 'learner'`, enrolment, from)
	}

	// Before the worker comes, and after it, the learner hears why they cannot complete.
	refused := func(want string) {
		t.Helper()
		r := e.do("POST", "/enrolments/"+id+"/complete", lapsed, "application/json", `{}`)
		e.expect(r, 409, "invalid-transition")
		if !strings.Contains(r.raw, want) {
			t.Fatalf("refusal = %s, want %q", r.raw, want)
		}
	}
	refused("after their access has ended")
	if n := end(); n != 1 {
		t.Fatalf("ended = %d, want 1", n)
	}
	refused("Your access to this run has ended")
	for enrolment, want := range map[string]string{
		id: "removed", finishedID: "completed", nowID: "enrolled", laterID: "enrolled", openID: "enrolled",
	} {
		if s := e.scalar(`SELECT status FROM enrolment WHERE id = $1`, enrolment); s != want {
			t.Errorf("enrolment %s = %s, want %s", enrolment, s, want)
		}
	}
	if n := end(); n != 0 {
		t.Fatalf("ended = %d again, want 0", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_event WHERE action = 'enrolment.remove' AND object_id = $1 AND actor_user_id IS NULL`, id); n != "1" {
		t.Fatalf("events = %s, want 1", n)
	}

	// More than one batch, in one call.
	e.exec(`WITH u AS (
		INSERT INTO app_user (oidc_subject, email, onboarding_ends_at)
		SELECT 'many|' || $2::text || i, 'many' || i || '@' || $2::text || '.test', now() FROM generate_series(1, 250) i RETURNING id
	), g AS (
		INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, valid_from, valid_to)
		SELECT u.id, r.id, 'run', $1, now() - interval '2 days', now() - interval '1 day' FROM u, role r WHERE r.name = 'learner'
	) INSERT INTO enrolment (user_id, run_id, joined_rev, status, source) SELECT id, $1, 1, 'enrolled', 'self' FROM u`, run, e.tag)
	if n := end(); n != 250 {
		t.Fatalf("ended = %d, want 250", n)
	}
}
