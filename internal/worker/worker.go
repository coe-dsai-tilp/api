// Package worker does the work of Core that no request starts. Today that is
// two tasks: moving Runs whose dates have come, and ending Enrolments whose end
// date has passed. It does not run queued Jobs yet.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/coe-dsai-tilp/api/internal/db"
)

// batch is how many Runs or Enrolments one statement changes, so that no transaction gets long.
const batch = 100

// MoveDueRuns sets the status of every Run whose dates have come (api.md
// section 5.4, Run states: the system moves), and returns how many it moved.
// Core's move_due_runs does it and writes the run.move AuditEvents. A Run that
// someone else has locked is left for the next call.
func MoveDueRuns(ctx context.Context, q db.Q, log *slog.Logger) (int, error) {
	return inBatches(func() (int, error) { return moveBatch(ctx, q, log) })
}

func moveBatch(ctx context.Context, q db.Q, log *slog.Logger) (int, error) {
	rows, err := q.Query(ctx, `SELECT run_id, old_status, new_status FROM move_due_runs($1)`, batch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var run, from, to string
		if err := rows.Scan(&run, &from, &to); err != nil {
			return n, err
		}
		n++
		log.Info("run moved", "run", run, "from", from, "to", to)
	}
	return n, rows.Err()
}

// EndLapsedEnrolments sets every enrolled Enrolment whose learner grants have all
// ended to removed, and returns how many it ended. Core's end_lapsed_enrolments
// does it and writes the enrolment.remove AuditEvents. An Enrolment that someone
// else has locked is left for the next call.
func EndLapsedEnrolments(ctx context.Context, q db.Q, log *slog.Logger) (int, error) {
	return inBatches(func() (int, error) { return endBatch(ctx, q, log) })
}

func endBatch(ctx context.Context, q db.Q, log *slog.Logger) (int, error) {
	rows, err := q.Query(ctx, `SELECT enrolment_id, user_id, run_id FROM end_lapsed_enrolments($1)`, batch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var enrolment, user, run string
		if err := rows.Scan(&enrolment, &user, &run); err != nil {
			return n, err
		}
		n++
		log.Info("enrolment ended", "enrolment", enrolment, "user", user, "run", run)
	}
	return n, rows.Err()
}

// inBatches calls one until it does less than a full batch, and returns the total.
func inBatches(one func() (int, error)) (int, error) {
	total := 0
	for {
		n, err := one()
		total += n
		if err != nil || n < batch {
			return total, err
		}
	}
}

// Every calls task at once and then every interval, until ctx ends. An error is
// logged, and the next call tries again. A call may take as long as limit.
func Every(ctx context.Context, log *slog.Logger, name string, interval, limit time.Duration, task func(context.Context) error) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		tctx, cancel := context.WithTimeout(ctx, limit)
		err := task(tctx)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Error("task failed", "task", name, "err", err)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}
