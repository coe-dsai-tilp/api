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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/bundle"
	"github.com/coe-dsai-tilp/api/internal/config"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/publish"
	"github.com/coe-dsai-tilp/api/internal/scan"
	"github.com/coe-dsai-tilp/api/internal/uploads"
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

// build publishes uploaded courses, once the scanner has proved that it works.
func build(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool, cfg config.Worker, content *uploads.S3) {
	clamd := scan.Clamd{Address: cfg.ClamdAddress, Max: bundle.DefaultLimits.File}
	for {
		log.Info("checking the scanner, which takes some minutes")
		err := clamd.Check(ctx)
		if err == nil {
			break
		}
		if ctx.Err() == nil {
			log.Error("the scanner does not work, so no course is published", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
	log.Info("the scanner works")
	builder := publish.Builder{
		Pool: pool, Log: log, Store: content, Scanner: clamd, Limits: bundle.DefaultLimits, Dir: cfg.Dir,
		Uploads: uploads.NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.UploadsBucket, cfg.S3AccessKey, cfg.S3SecretKey),
	}
	// The largest course that is let in takes about 10 minutes to scan _(assumed)_.
	worker.Queue{Pool: pool, Log: log, Limit: 90 * time.Minute, Handlers: map[string]worker.Handler{
		jobs.RevisionBuild: builder.Handle,
	}}.Run(ctx)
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
	if cfg.ForumURL == "" {
		log.Warn("FORUM_URL is not set: the forum gets no note about a rejected run")
	}
	// A queue of its own, so that a slow forum holds up nothing else.
	notes := worker.Queue{Pool: pool, Log: log, Handlers: map[string]worker.Handler{
		jobs.RunRejectionNote: worker.RejectionNote{URL: cfg.ForumURL, Token: cfg.ForumCallbackToken}.Do,
	}}
	tasks.Go(func() { notes.Run(ctx) })
	tasks.Go(func() {
		worker.Every(ctx, log, "requeue lost jobs", cfg.Interval, time.Minute, func(ctx context.Context) error {
			_, err := notes.RequeueLost(ctx)
			return err
		})
	})
	if cfg.PublicCopies() {
		content := uploads.NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.ContentBucket, cfg.S3AccessKey, cfg.S3SecretKey)
		copies := publish.PublicCopy{Pool: pool, Store: content}
		queue := worker.Queue{Pool: pool, Log: log, Handlers: map[string]worker.Handler{
			jobs.RunRebuildPublic: copies.Handle, jobs.RunPurge: copies.Handle,
		}}
		tasks.Go(func() { queue.Run(ctx) })
		if cfg.Builds() {
			// A queue of its own, as a build can take an hour, and a takedown must not wait.
			tasks.Go(func() { build(ctx, log, pool, cfg, content) })
		} else {
			log.Warn("CLAMD_ADDRESS is not set: uploaded courses stay queued")
		}
	} else {
		log.Warn("S3_CONTENT_BUCKET is not set: uploaded courses and takedowns of public files stay queued")
	}
	tasks.Wait()
	log.Info("shutting down")
	return nil
}
