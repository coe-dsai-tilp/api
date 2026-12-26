// Command forum-worker runs the forum background worker under the forum_worker
// database role: outbox Notice delivery, attachment object purges, and hourly
// retention cleanup via forum_cleanup_expired().
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/forum"
	"github.com/coe-dsai-tilp/api/internal/forumworker"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("forum-worker stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	dsn := os.Getenv("FORUM_WORKER_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	coreURL := strings.TrimRight(os.Getenv("CORE_URL"), "/")
	serviceToken := os.Getenv("FORUM_SERVICE_TOKEN")
	if dsn == "" || coreURL == "" || serviceToken == "" {
		return errors.New("DATABASE_URL (or FORUM_WORKER_DATABASE_URL), CORE_URL, and FORUM_SERVICE_TOKEN are required")
	}

	cfg := forumworker.DefaultConfig()
	if raw := os.Getenv("FORUM_WORKER_POLL_INTERVAL"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return errors.New("FORUM_WORKER_POLL_INTERVAL must be a positive duration")
		}
		cfg.PollInterval = d
	}
	if raw := os.Getenv("FORUM_WORKER_CLEANUP_INTERVAL"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return errors.New("FORUM_WORKER_CLEANUP_INTERVAL must be a positive duration")
		}
		cfg.CleanupInterval = d
	}
	if raw := os.Getenv("FORUM_WORKER_BATCH_SIZE"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return errors.New("FORUM_WORKER_BATCH_SIZE must be a positive integer")
		}
		cfg.BatchSize = n
	}
	if raw := os.Getenv("FORUM_WORKER_MAX_ATTEMPTS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return errors.New("FORUM_WORKER_MAX_ATTEMPTS must be a positive integer")
		}
		cfg.MaxAttempts = n
	}

	coreTimeout := 5 * time.Second
	if raw := os.Getenv("CORE_TIMEOUT"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return errors.New("CORE_TIMEOUT must be a positive duration")
		}
		coreTimeout = d
	}

	var storage forumworker.ObjectDeleter
	s3Endpoint := os.Getenv("FORUM_S3_ENDPOINT")
	s3Bucket := os.Getenv("FORUM_S3_BUCKET")
	s3Access := os.Getenv("FORUM_S3_ACCESS_KEY")
	s3Secret := os.Getenv("FORUM_S3_SECRET_KEY")
	if s3Endpoint != "" || s3Bucket != "" || s3Access != "" || s3Secret != "" {
		if s3Endpoint == "" || s3Bucket == "" || s3Access == "" || s3Secret == "" {
			return errors.New("set all FORUM_S3_ENDPOINT, FORUM_S3_BUCKET, FORUM_S3_ACCESS_KEY, and FORUM_S3_SECRET_KEY, or none")
		}
		region := os.Getenv("FORUM_S3_REGION")
		if region == "" {
			region = "us-east-1"
		}
		storage = forum.NewS3AttachmentStore(s3Endpoint, region, s3Bucket, s3Access, s3Secret)
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}
	poolCfg.ConnConfig.RuntimeParams["timezone"] = "Asia/Kolkata"
	poolCfg.ConnConfig.RuntimeParams["application_name"] = "commons-forum-worker"
	poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET ROLE forum_worker`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	pingCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = pool.Ping(pingCtx)
	cancel()
	if err != nil {
		return err
	}

	worker := &forumworker.Worker{
		DB:      &forumworker.PGDB{Pool: pool},
		Core:    forum.NewCore(coreURL, serviceToken, coreTimeout),
		Storage: storage,
		Cfg:     cfg,
		Log:     log,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Info("forum-worker started", "poll_interval", cfg.PollInterval.String(), "cleanup_interval", cfg.CleanupInterval.String(), "storage_enabled", storage != nil)
	return worker.Run(ctx)
}
