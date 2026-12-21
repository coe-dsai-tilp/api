// Package config reads the deployment configuration from the environment.
// Issuer and audience are configuration, not API-editable settings
// (api.md section 2, Tokens).
package config

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Config is the whole configuration.
type Config struct {
	Addr        string // LISTEN_ADDR, default :8080
	DatabaseURL string // DATABASE_URL, required

	OIDCIssuer   string // OIDC_ISSUER
	OIDCAudience string // OIDC_AUDIENCE
	OIDCJWKSURL  string // OIDC_JWKS_URL

	// DevAuth accepts unsigned dev:<name> tokens. Local demos only.
	DevAuth bool // DEV_AUTH=1
	Env     string

	CursorSecret []byte // CURSOR_SECRET; random per start if unset

	ClientIPHeader        string            // CLIENT_IP_HEADER, for example CF-Connecting-IP
	ProblemBase           string            // PROBLEM_BASE
	PublicBaseURL         string            // PUBLIC_BASE_URL, the CDN host for public content
	S3Endpoint            string            // S3_ENDPOINT, MinIO or S3 endpoint
	S3Region              string            // S3_REGION
	S3Bucket              string            // S3_UPLOADS_BUCKET
	S3AccessKey           string            // S3_ACCESS_KEY
	S3SecretKey           string            // S3_SECRET_KEY
	ContentHost           string            // CONTENT_HOST, gated content origin
	ContentTokenSecret    []byte            // CONTENT_TOKEN_SECRET
	InternalServiceTokens map[string]string // INTERNAL_SERVICE_TOKENS: JSON {"forum":"...","content-host":"..."}
}

// Load reads and checks the configuration. Warnings are for the log.
func Load() (Config, []string, error) {
	var warn []string
	c := Config{
		Addr:               env("LISTEN_ADDR", ":8080"),
		DatabaseURL:        os.Getenv("DATABASE_URL"),
		OIDCIssuer:         os.Getenv("OIDC_ISSUER"),
		OIDCAudience:       os.Getenv("OIDC_AUDIENCE"),
		OIDCJWKSURL:        os.Getenv("OIDC_JWKS_URL"),
		DevAuth:            os.Getenv("DEV_AUTH") == "1",
		Env:                env("APP_ENV", "development"),
		ClientIPHeader:     os.Getenv("CLIENT_IP_HEADER"),
		ProblemBase:        env("PROBLEM_BASE", "https://commons.example/problems/"),
		PublicBaseURL:      strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"),
		S3Endpoint:         env("S3_ENDPOINT", "https://s3.ap-south-1.amazonaws.com"),
		S3Region:           env("S3_REGION", "ap-south-1"),
		S3Bucket:           os.Getenv("S3_UPLOADS_BUCKET"),
		S3AccessKey:        os.Getenv("S3_ACCESS_KEY"),
		S3SecretKey:        os.Getenv("S3_SECRET_KEY"),
		ContentHost:        strings.TrimRight(os.Getenv("CONTENT_HOST"), "/"),
		ContentTokenSecret: []byte(os.Getenv("CONTENT_TOKEN_SECRET")),
	}
	if raw := os.Getenv("INTERNAL_SERVICE_TOKENS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.InternalServiceTokens); err != nil || len(c.InternalServiceTokens) == 0 {
			return c, nil, errors.New("INTERNAL_SERVICE_TOKENS must be a JSON object mapping service names to bearer tokens")
		}
		for name, token := range c.InternalServiceTokens {
			if name == "" || token == "" {
				return c, nil, errors.New("INTERNAL_SERVICE_TOKENS entries need a service name and non-empty token")
			}
		}
	}
	if c.DatabaseURL == "" {
		return c, nil, errors.New("DATABASE_URL is not set")
	}
	if c.S3Bucket != "" && (c.S3AccessKey == "" || c.S3SecretKey == "") {
		return c, nil, errors.New("set S3_ACCESS_KEY and S3_SECRET_KEY when S3_UPLOADS_BUCKET is set")
	}
	if c.ContentHost != "" && len(c.ContentTokenSecret) < 32 {
		return c, nil, errors.New("CONTENT_TOKEN_SECRET must be at least 32 bytes when CONTENT_HOST is set")
	}

	oidcSet := c.OIDCIssuer != "" || c.OIDCAudience != "" || c.OIDCJWKSURL != ""
	if oidcSet && (c.OIDCIssuer == "" || c.OIDCAudience == "" || c.OIDCJWKSURL == "") {
		return c, nil, errors.New("set all of OIDC_ISSUER, OIDC_AUDIENCE and OIDC_JWKS_URL, or none")
	}
	if !oidcSet && !c.DevAuth {
		return c, nil, errors.New("no identity provider: set the OIDC_* variables, or DEV_AUTH=1 for a local demo")
	}
	if c.DevAuth {
		if c.Env == "production" {
			return c, nil, errors.New("DEV_AUTH=1 is refused when APP_ENV=production")
		}
		warn = append(warn, "DEV_AUTH=1: unsigned dev tokens are accepted. Never use this in a deployment.")
	}

	if s := os.Getenv("CURSOR_SECRET"); s != "" {
		if len(s) < 32 {
			return c, nil, fmt.Errorf("CURSOR_SECRET must be at least 32 characters")
		}
		c.CursorSecret = []byte(s)
	} else {
		c.CursorSecret = make([]byte, 32)
		_, _ = rand.Read(c.CursorSecret)
		warn = append(warn, "CURSOR_SECRET is not set: cursors stop working at restart, and differ between instances.")
	}
	if !strings.HasSuffix(c.ProblemBase, "/") {
		c.ProblemBase += "/"
	}
	return c, warn, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
