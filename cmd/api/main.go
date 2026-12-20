// Command api runs the Core API server.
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

	"commons-api/internal/auth"
	"commons-api/internal/config"
	"commons-api/internal/identity"
	"commons-api/internal/server"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}

	// The in-memory store stands in for PostgreSQL until the pgx store exists.
	store := identity.NewMemStore(cfg.OnboardingWindow)

	var verifier auth.Verifier
	if cfg.DevAuth {
		verifier = auth.DevVerifier{}
		identity.SeedDemoUsers(store)
		log.Info("demo users seeded", "tokens", "dev:asha, dev:sam (suspended), dev:gone (erased)")
	} else {
		verifier = auth.NewJWKSVerifier(cfg.Issuer, cfg.Audience, cfg.JWKSURL)
	}

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: server.New(server.Deps{
			Verifier:     verifier,
			Users:        store,
			EmailPattern: cfg.EmailPattern,
			Logger:       log,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.Addr)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		log.Info("shutting down")
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
