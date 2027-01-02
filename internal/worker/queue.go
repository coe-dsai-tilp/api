package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Job is a queued Job that this worker has taken (api.md section 3, Job).
type Job struct {
	ID, Kind                             string
	CreatedBy, RunID, CourseID, UploadID *string
	Params                               json.RawMessage
	// Attempt is 1 for the first try. The database allows three, or 50 for a note to the forum.
	Attempt int
}

// Save writes what a Job made, in the transaction that also marks the Job as
// succeeded, so that both or neither are there. result and warnings are what
// GET /jobs/{job} shows.
type Save func(ctx context.Context, tx pgx.Tx) (result any, warnings []any, err error)

// Handler does the slow part of a Job, outside a transaction. It must stop when
// ctx ends, and doing the same Job again must do no harm. A *web.Error, from it or
// from Save, ends the Job for good, and people can read it. Any other error is
// logged, and the Job is tried again.
type Handler func(ctx context.Context, job Job) (Save, error)

// Queue takes queued Jobs, one at a time, and runs them. Core's take_job,
// keep_job, finish_job, fail_job and requeue_lost_jobs do the bookkeeping. More
// than one worker at a time is fine.
type Queue struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// Handlers by kind. A Job of another kind is never taken, and stays queued.
	Handlers map[string]Handler
	// Zero means the default. All are _(assumed)_.
	Poll  time.Duration // how often to look when nothing is queued: 5s
	Keep  time.Duration // how often to say that a Job is still in work: 1m
	Limit time.Duration // how long one try may take: 30m
}

const (
	// silent is how long after its last sign of life a worker is given up.
	silent = 5 * time.Minute
	// callLimit is for one short call to the database.
	callLimit = 10 * time.Second
	// saveLimit is for Save. It has to end well before silent.
	saveLimit = 2 * time.Minute
)

var errLost = errors.New("the job is no longer this worker's")

// Run works until ctx ends. A Job that is in work then is put back in the queue. That
// counts as a try, so a third shutdown in the middle of the same Job fails it.
func (q Queue) Run(ctx context.Context) {
	kinds := make([]string, 0, len(q.Handlers))
	for k := range q.Handlers {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	if len(kinds) == 0 {
		return
	}
	for ctx.Err() == nil {
		job, err := q.take(ctx, kinds)
		if err != nil && ctx.Err() == nil {
			q.Log.Error("cannot take a job", "err", err)
		}
		if job != nil {
			q.do(ctx, *job)
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(or(q.Poll, 5*time.Second)):
		}
	}
}

// RequeueLost gives up on workers that have gone silent, and returns how many Jobs
// they had. Core queues such a Job again, or fails it after its third try.
func (q Queue) RequeueLost(ctx context.Context) (int, error) {
	var n int
	err := q.Pool.QueryRow(ctx, `SELECT requeue_lost_jobs($1, $2)`, internal(), silent).Scan(&n)
	if err == nil && n > 0 {
		q.Log.Warn("lost jobs", "jobs", n)
	}
	return n, err
}

// take returns nil if no Job is due. Once a Job is taken it has to be worked on, so
// a shutdown does not stop the call halfway.
func (q Queue) take(ctx context.Context, kinds []string) (*Job, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	var j Job
	err := q.Pool.QueryRow(ctx, `SELECT id::text, kind, created_by::text, run_id::text, course_id::text,
		upload_id::text, params, attempts FROM take_job($1)`, kinds).
		Scan(&j.ID, &j.Kind, &j.CreatedBy, &j.RunID, &j.CourseID, &j.UploadID, &j.Params, &j.Attempt)
	if db.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (q Queue) do(ctx context.Context, job Job) {
	log := q.Log.With("job", job.ID, "kind", job.Kind, "attempt", job.Attempt)
	start := time.Now()
	save, err := q.work(ctx, log, job)
	if err == nil {
		err = q.finish(ctx, job, save)
	}
	switch {
	case err == nil:
		log.Info("job done", "took", time.Since(start).String())
		return
	case lost(err):
		log.Warn("job lost to another worker")
		return
	}

	// Only what a handler says on purpose reaches people.
	problem, again := internal(), true
	var p *web.Error
	if errors.As(err, &p) && p != nil && p.Kind.Status < 500 {
		problem, again = p.Body(), false
	}
	status, ferr := q.fail(ctx, job, problem, again)
	switch {
	case lost(ferr):
		log.Warn("job lost to another worker", "err", err)
	case ferr != nil:
		// RequeueLost finds it later.
		log.Error("cannot record that the job failed", "err", err, "record_err", ferr)
	default:
		log.Error("job failed", "err", err, "status", status)
	}
}

// fail records that a try did not work. It asks again if the connection was cut.
// Only a problem that cannot be stored, such as one with a zero byte in it, is replaced.
func (q Queue) fail(ctx context.Context, job Job, problem map[string]any, again bool) (status string, err error) {
	for range 3 {
		body, jerr := json.Marshal(problem)
		if jerr != nil {
			body, _ = json.Marshal(internal())
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
		err = q.Pool.QueryRow(fctx, `SELECT fail_job($1, $2, $3, $4)`, job.ID, job.Attempt, body, again).Scan(&status)
		cancel()
		if err == nil || lost(err) {
			break
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) && strings.HasPrefix(pe.Code, "22") { // data exception
			problem = internal()
		}
	}
	return status, err
}

// work runs the handler, and tells the database meanwhile that the Job is in work.
// It returns only after the last such call, which would wait for finish otherwise.
func (q Queue) work(ctx context.Context, log *slog.Logger, job Job) (save Save, err error) {
	ctx, cancel := context.WithTimeout(ctx, or(q.Limit, 30*time.Minute))
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	done := make(chan struct{})
	var keeper sync.WaitGroup
	keeper.Go(func() { q.keep(ctx, log, job, done, stop) })
	defer func() {
		if r := recover(); r != nil {
			save, err = nil, fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
		close(done)
		keeper.Wait()
		if errors.Is(context.Cause(ctx), errLost) {
			save, err = nil, errLost
		}
	}()
	save, err = q.Handlers[job.Kind](ctx, job)
	if err == nil && save == nil {
		err = errors.New("the handler returned nothing to save")
	}
	return save, err
}

// keep calls keep_job until done. It stops the handler if the Job was given to
// another worker, or if the database could not be reached for so long that it may be.
func (q Queue) keep(ctx context.Context, log *slog.Logger, job Job, done <-chan struct{}, stop context.CancelCauseFunc) {
	tick := time.NewTicker(or(q.Keep, time.Minute))
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		asked := time.Now()
		kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
		var mine bool
		err := q.Pool.QueryRow(kctx, `SELECT keep_job($1, $2)`, job.ID, job.Attempt).Scan(&mine)
		cancel()
		switch {
		case err == nil && mine:
			last = asked
		case err == nil, time.Since(last) > silent-time.Minute:
			stop(errLost)
			return
		default:
			log.Warn("cannot say that the job is in work", "err", err)
		}
	}
}

// finish saves the work and ends the Job in one transaction. A shutdown lets it end.
func (q Queue) finish(ctx context.Context, job Job, save Save) (err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveLimit)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return db.Tx(ctx, q.Pool, func(tx pgx.Tx) error {
		// If the network is cut now, the server would keep the Job locked for hours.
		if _, err := tx.Exec(ctx, `SELECT set_config('idle_in_transaction_session_timeout', $1, true)`, strconv.FormatInt(saveLimit.Milliseconds(), 10)); err != nil {
			return err
		}
		result, warnings, err := save(ctx, tx)
		if err != nil {
			return err
		}
		if warnings == nil {
			warnings = []any{}
		}
		// Encoded here: pgx would take a string for JSON that is ready.
		res, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT finish_job($1, $2, $3, $4)`, job.ID, job.Attempt, res, warnings)
		return err
	})
}

// internal is what people see of an error that is not theirs.
func internal() map[string]any { return web.Problem(web.Internal, "").Body() }

func lost(err error) bool {
	var pe *pgconn.PgError
	return errors.Is(err, errLost) || errors.As(err, &pe) && pe.Code == "55000" && pe.Message == "job-not-yours"
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
