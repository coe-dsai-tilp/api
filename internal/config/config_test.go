package config

import (
	"strings"
	"testing"
)

func setBaseEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://localhost/test")
	t.Setenv("DEV_AUTH", "0")
	t.Setenv("OIDC_ISSUER", "https://issuer.example")
	t.Setenv("OIDC_AUDIENCE", "api")
	t.Setenv("OIDC_JWKS_URL", "https://issuer.example/jwks")
	t.Setenv("CURSOR_SECRET", "")
	t.Setenv("CONTENT_TOKEN_SECRET", "")
}

func TestProductionRequiresPersistentSecrets(t *testing.T) {
	setBaseEnvironment(t)
	t.Setenv("APP_ENV", "production")
	_, _, err := Load()
	if err == nil || !strings.Contains(err.Error(), "CURSOR_SECRET") {
		t.Fatalf("Load() error = %v, want missing CURSOR_SECRET", err)
	}

	t.Setenv("CURSOR_SECRET", strings.Repeat("c", 32))
	_, _, err = Load()
	if err == nil || !strings.Contains(err.Error(), "CONTENT_TOKEN_SECRET") {
		t.Fatalf("Load() error = %v, want missing CONTENT_TOKEN_SECRET", err)
	}

	t.Setenv("CONTENT_TOKEN_SECRET", strings.Repeat("t", 32))
	if _, _, err := Load(); err != nil {
		t.Fatalf("Load() with both secrets: %v", err)
	}
}

func TestDevelopmentCanGenerateEphemeralSecrets(t *testing.T) {
	setBaseEnvironment(t)
	t.Setenv("APP_ENV", "development")
	c, _, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if len(c.CursorSecret) != 32 || len(c.ContentSecret) != 32 {
		t.Fatalf("generated secret lengths = %d, %d", len(c.CursorSecret), len(c.ContentSecret))
	}
}
