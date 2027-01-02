package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestDevAuthOnlyInDevelopment(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://forum@127.0.0.1:1/none?connect_timeout=1")
	t.Setenv("CORE_URL", "http://127.0.0.1:1")
	t.Setenv("FORUM_SERVICE_TOKEN", "token")
	t.Setenv("CURSOR_SECRET", strings.Repeat("x", 32))
	for _, k := range []string{"OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("DEV_AUTH", "1")
	// An allowed one goes on to the database, which is not there.
	for env, refused := range map[string]bool{"development": false, "": false, "staging": true, "production": true, "Development": true} {
		t.Setenv("APP_ENV", env)
		err := run(slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err == nil || strings.Contains(err.Error(), "DEV_AUTH") != refused {
			t.Errorf("APP_ENV=%q: %v, want refused %v", env, err, refused)
		}
	}
}
