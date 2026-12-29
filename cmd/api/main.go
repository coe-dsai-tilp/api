// Command api runs the Core API of the commons platform.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/config"
	"github.com/coe-dsai-tilp/api/internal/content"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/runs"
	"github.com/coe-dsai-tilp/api/internal/server"
	"github.com/coe-dsai-tilp/api/internal/service"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, warnings, err := config.Load()
	if err != nil {
		return err
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	web.ProblemBase = cfg.ProblemBase
	web.Logger = log

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	services, err := service.Parse(cfg.ServiceTokens)
	if err != nil {
		return err
	}

	verifier := auth.Multi{Dev: cfg.DevAuth}
	if cfg.OIDCIssuer != "" {
		verifier.OIDC = &auth.OIDC{Issuer: cfg.OIDCIssuer, Audience: cfg.OIDCAudience, JWKSURL: cfg.OIDCJWKSURL}
	}

	var uploadStore uploads.Store
	if cfg.S3Bucket != "" {
		uploadStore = uploads.NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket, cfg.S3AccessKey, cfg.S3SecretKey)
	}
	var forumClient *runs.ForumNoteClient
	if cfg.ForumURL != "" && cfg.ForumCallbackToken != "" {
		forumClient = runs.NewForumNoteClient(cfg.ForumURL, cfg.ForumCallbackToken)
	}
	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: server.New(server.Deps{
			Pool:                  pool,
			Verifier:              verifier,
			Pager:                 web.NewPager(cfg.CursorSecret),
			Log:                   log,
			ClientIPHeader:        cfg.ClientIPHeader,
			CORSOrigins:           cfg.CORSOrigins,
			CourseSearchRateLimit: cfg.CourseSearchRateLimit,
			UserSearchRateLimit:   cfg.UserSearchRateLimit,
			PublicBaseURL:         cfg.PublicBaseURL,
			UploadStore:           uploadStore,
			ContentSigner:         content.Signer{Secret: cfg.ContentSecret, BaseURL: cfg.ContentBaseURL},
			Services:              services,
			Forum:                 forumClient,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Addr, "dev_auth", cfg.DevAuth)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
	return nil
}
