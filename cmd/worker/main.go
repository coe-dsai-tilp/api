// Command worker does the regular work of Core that no request starts
// (internal/worker). Run it next to the API. More than one at a time is fine.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coe-dsai-tilp/api/internal/config"
	"github.com/coe-dsai-tilp/api/internal/db"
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

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	log.Info("working", "interval", cfg.Interval.String())
	worker.Every(ctx, log, "move due runs", cfg.Interval, time.Minute, func(ctx context.Context) error {
		_, err := worker.MoveDueRuns(ctx, pool, log)
		return err
	})
	log.Info("shutting down")
	return nil
}
