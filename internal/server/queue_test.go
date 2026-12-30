package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/web"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// These tests need Core's job queue functions. No API call queues a guardian.notify
// Job, so they use that kind, and first end what an earlier run left.
const testKind = "guardian.notify"

type queueEnv struct {
	*env
	queue worker.Queue
	owner string
}

func setupQueue(t *testing.T, h worker.Handler) *queueEnv {
	t.Helper()
	e := setup(t)
	e.exec(`UPDATE job SET status = 'failed', finished_at = now(), problem = '{}' WHERE kind = $1 AND status IN ('queued', 'processing')`, testKind)
	return &queueEnv{e, worker.Queue{
		Pool: e.workerPool(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Handlers: map[string]worker.Handler{testKind: h}, Poll: 20 * time.Millisecond, Keep: 20 * time.Millisecond,
	}, e.user("learner")}
}

func (e *queueEnv) add() string {
	e.t.Helper()
	return e.scalar(`INSERT INTO job (kind, created_by, params) VALUES ($1, $2, '{"n": 1}') RETURNING id::text`, testKind, e.userID(e.owner))
}

func (e *queueEnv) status(id string) string {
	e.t.Helper()
	return e.scalar(`SELECT status || ' ' || attempts FROM job WHERE id = $1`, id)
}

// run works until the Job has the wanted status, or fails the test.
func (e *queueEnv) run(id, want string) {
	e.t.Helper()
	ctx, stop := context.WithCancel(e.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.queue.Run(ctx) }()
	e.wait(id, want)
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		e.t.Fatal("the queue did not stop")
	}
	if s := e.status(id); s != want {
		e.t.Fatalf("after the end: %s, want %s", s, want)
	}
}

func (e *queueEnv) wait(id, want string) {
	e.t.Helper()
	for end := time.Now().Add(10 * time.Second); e.status(id) != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			e.t.Fatalf("status %q, want %q", e.status(id), want)
		}
	}
}

func saves(result any, warnings ...any) worker.Save {
	return func(context.Context, pgx.Tx) (any, []any, error) { return result, warnings, nil }
}

func TestQueueRunsAJob(t *testing.T) {
	var got worker.Job
	e := setupQueue(t, func(_ context.Context, j worker.Job) (worker.Save, error) {
		got = j
		time.Sleep(100 * time.Millisecond) // a few signs of life
		return saves(map[string]any{"rev_no": 4}, "alt text"), nil
	})
	id := e.add()
	other := e.scalar(`INSERT INTO job (kind) VALUES ('repo.sync_access') RETURNING id::text`)
	e.run(id, "succeeded 1")
	if got.ID != id || got.Kind != testKind || got.Attempt != 1 || got.CreatedBy == nil || got.RunID != nil || !strings.Contains(string(got.Params), "1") {
		t.Errorf("job = %+v", got)
	}
	if s := e.status(other); s != "queued 0" {
		t.Errorf("a kind without a handler: %s", s)
	}
	e.exec(`DELETE FROM job WHERE id = $1`, other)
	r := e.do("GET", "/jobs/"+id, e.owner, "", "")
	e.expect(r, 200, "")
	if b, _ := json.Marshal([]any{r.body["status"], r.body["result"], r.body["warnings"]}); string(b) != `["succeeded",{"rev_no":4},["alt text"]]` {
		t.Errorf("GET /jobs: %s", b)
	}
}

// A result that is a string stays one.
func TestQueueStringResult(t *testing.T) {
	e := setupQueue(t, func(context.Context, worker.Job) (worker.Save, error) { return saves("{not json"), nil })
	id := e.add()
	e.run(id, "succeeded 1")
	if s := e.scalar(`SELECT result #>> '{}' FROM job WHERE id = $1`, id); s != "{not json" {
		t.Errorf("result = %s", s)
	}
}

func TestQueueFailures(t *testing.T) {
	fault := web.Problem(web.Validation, "There is no manifest.").With("path", "manifest.json")
	inSave := func(err error) worker.Handler {
		return func(context.Context, worker.Job) (worker.Save, error) {
			return func(ctx context.Context, tx pgx.Tx) (any, []any, error) {
				if _, terr := tx.Exec(ctx, `SELECT 1`); terr != nil {
					return nil, nil, terr
				}
				if err == nil {
					panic("secret")
				}
				return nil, nil, err
			}, nil
		}
	}
	for name, c := range map[string]struct {
		h      worker.Handler
		status string
	}{
		"problem":         {func(context.Context, worker.Job) (worker.Save, error) { return nil, fault }, "failed 1"},
		"problem in save": {inSave(fault), "failed 1"},
		"error":           {func(context.Context, worker.Job) (worker.Save, error) { return nil, errors.New("secret") }, "queued 1"},
		"error in save":   {inSave(errors.New("secret")), "queued 1"},
		"panic":           {func(context.Context, worker.Job) (worker.Save, error) { panic("secret") }, "queued 1"},
		"panic in save":   {inSave(nil), "queued 1"},
		"nothing to save": {func(context.Context, worker.Job) (worker.Save, error) { return nil, nil }, "queued 1"},
		"unusable result": {func(context.Context, worker.Job) (worker.Save, error) { return saves(make(chan int)), nil }, "queued 1"},
		"nil problem":     {func(context.Context, worker.Job) (worker.Save, error) { var p *web.Error; return nil, p }, "queued 1"},
		"internal problem": {func(context.Context, worker.Job) (worker.Save, error) {
			return nil, web.Problem(web.Internal, "secret")
		}, "queued 1"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setupQueue(t, c.h)
			id := e.add()
			e.run(id, c.status)
			if c.status == "failed 1" {
				if s := e.scalar(`SELECT concat_ws(' ', problem->>'type', problem->>'detail', problem->>'path') FROM job WHERE id = $1`, id); s != web.ProblemBase+"validation There is no manifest. manifest.json" {
					t.Errorf("problem = %s", s)
				}
				return
			}
			// The third try is the last, and tells nobody the reason.
			e.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
				UPDATE job SET attempts = 2, updated_at = now() - interval '1 hour' WHERE id = '` + id + `'; END $$`)
			e.run(id, "failed 3")
			if s := e.scalar(`SELECT problem::text FROM job WHERE id = $1`, id); strings.Contains(s, "secret") || !strings.Contains(s, web.ProblemBase+"internal") {
				t.Errorf("problem = %s", s)
			}
		})
	}
}

// A problem that the database cannot store still ends the Job.
func TestQueueUnusableProblem(t *testing.T) {
	for _, p := range []*web.Error{web.Problem(web.Validation, "a\x00b"), web.Problem(web.Validation, "x").With("f", func() {})} {
		e := setupQueue(t, func(context.Context, worker.Job) (worker.Save, error) { return nil, p })
		id := e.add()
		e.run(id, "failed 1")
		if s := e.scalar(`SELECT problem->>'type' FROM job WHERE id = $1`, id); s != web.ProblemBase+"internal" {
			t.Errorf("problem = %s", s)
		}
	}
}

// cutter ends the connection on which fail_job is about to be called, once.
type cutter struct {
	e    *queueEnv
	done bool
}

func (c *cutter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "fail_job") && !c.done {
		c.done = true
		c.e.exec(`SELECT pg_terminate_backend($1, 5000)`, conn.PgConn().PID())
	}
	return ctx
}

func (c *cutter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// If the connection is cut when the problem is recorded, people still get to read it.
func TestQueueCutWhileFailing(t *testing.T) {
	e := setupQueue(t, func(context.Context, worker.Job) (worker.Save, error) {
		return nil, web.Problem(web.Validation, "real reason")
	})
	cut := &cutter{e: e}
	cfg := e.queue.Pool.Config()
	cfg.ConnConfig.Tracer = cut
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.queue.Pool = pool
	id := e.add()
	e.run(id, "failed 1")
	if s := e.scalar(`SELECT problem->>'detail' FROM job WHERE id = $1`, id); s != "real reason" || !cut.done {
		t.Errorf("detail = %s, cut %v", s, cut.done)
	}
}

// What Save wrote is gone if the Job cannot be finished with it.
func TestQueueSavesAllOrNothing(t *testing.T) {
	var e *queueEnv
	e = setupQueue(t, func(_ context.Context, j worker.Job) (worker.Save, error) {
		return func(ctx context.Context, tx pgx.Tx) (any, []any, error) {
			if _, err := tx.Exec(ctx, `SELECT pg_notify('queue_test', $1)`, j.ID); err != nil {
				return nil, nil, err
			}
			// Another worker has it by now.
			e.exec(`UPDATE job SET attempts = attempts + 1 WHERE id = $1`, j.ID)
			return nil, nil, nil
		}, nil
	})
	conn, err := pgx.Connect(t.Context(), e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `LISTEN queue_test`); err != nil {
		t.Fatal(err)
	}
	e.run(e.add(), "processing 2")
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if n, err := conn.WaitForNotification(ctx); err == nil {
		t.Errorf("saved for a lost job: %s", n.Payload)
	}
}

// A handler is stopped when its Job was given to another worker, and leaves it alone.
func TestQueueLosesAJob(t *testing.T) {
	stopped := make(chan error, 1)
	e := setupQueue(t, func(ctx context.Context, _ worker.Job) (worker.Save, error) {
		<-ctx.Done()
		stopped <- context.Cause(ctx)
		return saves(nil), nil
	})
	id := e.add()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.queue.Run(ctx) }()
	e.wait(id, "processing 1")
	e.exec(`UPDATE job SET attempts = 2 WHERE id = $1`, id)
	select {
	case err := <-stopped:
		if err == nil || errors.Is(err, context.Canceled) {
			t.Errorf("cause = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the handler was not stopped")
	}
	stop()
	<-done
	if s := e.status(id); s != "processing 2" {
		t.Errorf("status = %s", s)
	}
}

// On a shutdown, and after Limit, a Job goes back to the queue.
func TestQueueStopsAJob(t *testing.T) {
	hang := func(ctx context.Context, _ worker.Job) (worker.Save, error) { <-ctx.Done(); return nil, ctx.Err() }
	e := setupQueue(t, hang)
	id := e.add()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.queue.Run(ctx) }()
	e.wait(id, "processing 1")
	stop()
	<-done
	if s := e.status(id); s != "queued 1" {
		t.Errorf("after a shutdown: %s", s)
	}
	e = setupQueue(t, hang)
	e.queue.Limit = 50 * time.Millisecond
	e.run(e.add(), "queued 1")
}

func TestQueueRequeuesLostJobs(t *testing.T) {
	e := setupQueue(t, nil)
	lost, kept := e.add(), e.add()
	// The trigger on job would set updated_at to now.
	e.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
		UPDATE job SET status = 'processing', attempts = 1, started_at = now(),
		       updated_at = now() - CASE id WHEN '` + lost + `' THEN interval '6 minutes' ELSE interval '4 minutes' END
		 WHERE id IN ('` + lost + `', '` + kept + `'); END $$`)
	if _, err := e.queue.RequeueLost(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a, b := e.status(lost), e.status(kept); a != "queued 1" || b != "processing 1" {
		t.Errorf("lost %s, kept %s", a, b)
	}
}
