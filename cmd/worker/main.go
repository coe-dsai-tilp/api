// Command worker does the work of Core that no request waits for
// (internal/worker). Run it next to the API. More than one at a time is fine.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/coe-dsai-tilp/api/internal/config"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.LoadWorker()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	web.ProblemBase = cfg.ProblemBase

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	log.Info("working", "interval", cfg.Interval.String())
	// Side by side, so that one that hangs or fails does not hold up the other.
	var tasks sync.WaitGroup
	tasks.Go(func() {
		worker.Every(ctx, log, "move due runs", cfg.Interval, time.Minute, func(ctx context.Context) error {
			_, err := worker.MoveDueRuns(ctx, pool, log)
			return err
		})
	})
	tasks.Go(func() {
		worker.Every(ctx, log, "end lapsed enrolments", cfg.Interval, time.Minute, func(ctx context.Context) error {
			_, err := worker.EndLapsedEnrolments(ctx, pool, log)
			return err
		})
	})
	// Add a kind only when its handler does the whole Job. A Job of any other kind
	// stays queued.
	queue := worker.Queue{Pool: pool, Log: log, Handlers: map[string]worker.Handler{}}
	if len(queue.Handlers) > 0 {
		tasks.Go(func() { queue.Run(ctx) })
		tasks.Go(func() {
			worker.Every(ctx, log, "requeue lost jobs", cfg.Interval, time.Minute, func(ctx context.Context) error {
				_, err := queue.RequeueLost(ctx)
				return err
			})
		})
	}
	tasks.Wait()
	log.Info("shutting down")
	return nil
}
