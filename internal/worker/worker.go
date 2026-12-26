// Package worker does the work of Core that no request starts. Today that is
// one task, moving Runs whose dates have come. It does not run queued Jobs yet.
package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/coe-dsai-tilp/api/internal/db"
)

// batch is how many Runs one statement moves, so that no transaction gets long.
const batch = 100

// MoveDueRuns sets the status of every Run whose dates have come (api.md
// section 5.4, Run states: the system moves), and returns how many it moved.
// Core's move_due_runs does it and writes the run.move AuditEvents. A Run that
// someone else has locked is left for the next call.
func MoveDueRuns(ctx context.Context, q db.Q, log *slog.Logger) (int, error) {
	total := 0
	for {
		n, err := moveBatch(ctx, q, log)
		total += n
		if err != nil || n < batch {
			return total, err
		}
	}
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
