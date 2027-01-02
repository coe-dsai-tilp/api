// Command forum runs the standalone forum HTTP API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/forum"
	"github.com/coe-dsai-tilp/api/internal/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("forum stopped", "err", err)
		os.Exit(1)
	}
}

func openRolePool(ctx context.Context, dsn, role string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "Asia/Kolkata"
	cfg.ConnConfig.RuntimeParams["application_name"] = "commons-forum"
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET ROLE `+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func run(log *slog.Logger) error {
	dsn := os.Getenv("DATABASE_URL")
	coreURL := strings.TrimRight(os.Getenv("CORE_URL"), "/")
	serviceToken := os.Getenv("FORUM_SERVICE_TOKEN")
	if dsn == "" || coreURL == "" || serviceToken == "" {
		return errors.New("DATABASE_URL, CORE_URL, and FORUM_SERVICE_TOKEN are required")
	}
	env := os.Getenv("APP_ENV")
	if env == "" {
		env = "development"
	}
	dev := os.Getenv("DEV_AUTH") == "1"
	issuer, audience, jwks := os.Getenv("OIDC_ISSUER"), os.Getenv("OIDC_AUDIENCE"), os.Getenv("OIDC_JWKS_URL")
	oidcConfigured := issuer != "" || audience != "" || jwks != ""
	if oidcConfigured && (issuer == "" || audience == "" || jwks == "") {
		return errors.New("set all OIDC_ISSUER, OIDC_AUDIENCE, and OIDC_JWKS_URL, or none")
	}
	if !dev && !oidcConfigured {
		return errors.New("configure OIDC_* or DEV_AUTH=1 for local development")
	}
	if dev && env != "development" {
		return errors.New("DEV_AUTH=1 is allowed only when APP_ENV=development")
	}
	addr := os.Getenv("FORUM_ADDR")
	if addr == "" {
		addr = ":8090"
	}
	problemBase := os.Getenv("PROBLEM_BASE")
	if problemBase == "" {
		problemBase = "https://commons.example/problems/"
	}
	web.ProblemBase = strings.TrimRight(problemBase, "/") + "/"
	web.Logger = log

	cursorSecret := os.Getenv("CURSOR_SECRET")
	if len(cursorSecret) < 32 {
		if env == "production" {
			return errors.New("CURSOR_SECRET must be at least 32 characters in production")
		}
		cursorSecret = "local-forum-cursor-secret-change-me"
		log.Warn("CURSOR_SECRET is not set or too short; cursors stop working on restart")
	}

	callbackToken := os.Getenv("FORUM_CALLBACK_TOKEN")
	if callbackToken == "" {
		callbackToken = serviceToken
		log.Warn("FORUM_CALLBACK_TOKEN is not set; reusing FORUM_SERVICE_TOKEN for inbound Core callbacks")
	}

	baseCtx := context.Background()
	pool, err := openRolePool(baseCtx, dsn, "forum_app")
	if err != nil {
		return err
	}
	defer pool.Close()

	var erasurePool *pgxpool.Pool
	if erasureDSN := os.Getenv("FORUM_ERASURE_DATABASE_URL"); erasureDSN != "" {
		erasurePool, err = openRolePool(baseCtx, erasureDSN, "forum_worker")
		if err != nil {
			return err
		}
		defer erasurePool.Close()
	} else {
		log.Warn("FORUM_ERASURE_DATABASE_URL is not set; POST /internal/erasures will call forum_erase_user on the forum_app pool with forum.user_id unset")
	}

	var attachments forum.AttachmentStore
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
		attachments = forum.NewS3AttachmentStore(s3Endpoint, region, s3Bucket, s3Access, s3Secret)
	}

	maxAttach := forum.DefaultAttachmentMaxBytes
	if raw := os.Getenv("FORUM_ATTACHMENT_MAX_BYTES"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return errors.New("FORUM_ATTACHMENT_MAX_BYTES must be a positive integer")
		}
		maxAttach = n
	}

	var verifier auth.Verifier = auth.Multi{Dev: dev}
	if oidcConfigured {
		verifier = auth.Multi{Dev: dev, OIDC: &auth.OIDC{Issuer: issuer, Audience: audience, JWKSURL: jwks}}
	}
	coreTimeout := 3 * time.Second
	if raw := os.Getenv("CORE_TIMEOUT"); raw != "" {
		coreTimeout, err = time.ParseDuration(raw)
		if err != nil || coreTimeout <= 0 {
			return errors.New("CORE_TIMEOUT must be a positive duration")
		}
	}

	var idemStore forum.IdempotencyStore = forum.NewPGIdempotencyStore(pool)
	if os.Getenv("FORUM_DB_IDEMPOTENCY") == "0" {
		log.Warn("FORUM_DB_IDEMPOTENCY=0: using in-memory idempotency store (not safe across restarts or replicas)")
		idemStore = forum.NewMemoryIdempotencyStore()
	}

	handler := (&forum.Server{
		Store:              forum.NewPGStore(pool, erasurePool),
		Pool:               pool,
		ErasurePool:        erasurePool,
		Verifier:           verifier,
		Core:               forum.NewCore(coreURL, serviceToken, coreTimeout),
		Pager:              web.NewPager([]byte(cursorSecret)),
		Idempotency:        idemStore,
		Attachments:        attachments,
		MaxAttachmentBytes: maxAttach,
		CallbackToken:      callbackToken,
		Logger:             log,
	}).Handler(splitCSV(os.Getenv("CORS_ORIGINS")))

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		log.Info("forum listening", "addr", addr, "dev_auth", dev, "attachments_enabled", attachments != nil)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
	return nil
}

func splitCSV(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
