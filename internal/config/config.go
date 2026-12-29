// Package config reads the deployment configuration from the environment.
// Issuer and audience are configuration, not API-editable settings
// (api.md section 2, Tokens).
package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strconv"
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

	ClientIPHeader        string // CLIENT_IP_HEADER, for example CF-Connecting-IP
	CORSOrigins           []string
	CourseSearchRateLimit int
	UserSearchRateLimit   int
	ProblemBase           string // PROBLEM_BASE
	PublicBaseURL         string // PUBLIC_BASE_URL, the CDN host for public content

	// S3 upload store (sahil uploads endpoints; kept from the sahil side
	// of the merge, as feature config had no upload-store fields).
	S3Endpoint  string // S3_ENDPOINT, MinIO or S3 endpoint
	S3Region    string // S3_REGION
	S3Bucket    string // S3_UPLOADS_BUCKET
	S3AccessKey string // S3_ACCESS_KEY
	S3SecretKey string // S3_SECRET_KEY

	// ContentBaseURL is the content host for gated items (api.md flow 3),
	// and ContentSecret signs its start tokens. The content host's proxy
	// checks them with the same secret.
	ContentBaseURL string // CONTENT_BASE_URL
	ContentSecret  []byte // CONTENT_TOKEN_SECRET; random per start if unset

	// ServiceTokens holds one credential per calling service
	// (api-internal.md section 2): name=token pairs, comma separated.
	ServiceTokens string // SERVICE_TOKENS

	// Optional forum internal notes endpoint for rejected Runs.
	ForumURL           string // FORUM_URL
	ForumCallbackToken string // FORUM_CALLBACK_TOKEN
}

// Load reads and checks the configuration. Warnings are for the log.
func Load() (Config, []string, error) {
	var warn []string
	c := Config{
		Addr:                  env("LISTEN_ADDR", ":8080"),
		DatabaseURL:           os.Getenv("DATABASE_URL"),
		OIDCIssuer:            os.Getenv("OIDC_ISSUER"),
		OIDCAudience:          os.Getenv("OIDC_AUDIENCE"),
		OIDCJWKSURL:           os.Getenv("OIDC_JWKS_URL"),
		DevAuth:               os.Getenv("DEV_AUTH") == "1",
		Env:                   env("APP_ENV", "development"),
		ClientIPHeader:        os.Getenv("CLIENT_IP_HEADER"),
		CORSOrigins:           splitCSV(os.Getenv("CORS_ORIGINS")),
		CourseSearchRateLimit: 120,
		UserSearchRateLimit:   30, // assumed
		ProblemBase:           env("PROBLEM_BASE", "https://commons.example/problems/"),
		PublicBaseURL:         strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"),
		S3Endpoint:            env("S3_ENDPOINT", "https://s3.ap-south-1.amazonaws.com"),
		S3Region:              env("S3_REGION", "ap-south-1"),
		S3Bucket:              os.Getenv("S3_UPLOADS_BUCKET"),
		S3AccessKey:           os.Getenv("S3_ACCESS_KEY"),
		S3SecretKey:           os.Getenv("S3_SECRET_KEY"),
		ContentBaseURL:        strings.TrimRight(os.Getenv("CONTENT_BASE_URL"), "/"),
		ServiceTokens:         os.Getenv("SERVICE_TOKENS"),
		ForumURL:              strings.TrimRight(os.Getenv("FORUM_URL"), "/"),
		ForumCallbackToken:    os.Getenv("FORUM_CALLBACK_TOKEN"),
	}
	if c.DatabaseURL == "" {
		return c, nil, errors.New("DATABASE_URL is not set")
	}
	if s := os.Getenv("COURSE_SEARCH_RATE_LIMIT"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100000 {
			return c, nil, errors.New("COURSE_SEARCH_RATE_LIMIT must be an integer from 1 through 100000")
		}
		c.CourseSearchRateLimit = n
	}
	if s := os.Getenv("USER_SEARCH_RATE_LIMIT"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100000 {
			return c, nil, errors.New("USER_SEARCH_RATE_LIMIT must be an integer from 1 through 100000")
		}
		c.UserSearchRateLimit = n
	}
	if c.S3Bucket != "" && (c.S3AccessKey == "" || c.S3SecretKey == "") {
		return c, nil, errors.New("set S3_ACCESS_KEY and S3_SECRET_KEY when S3_UPLOADS_BUCKET is set")
	}

	oidcSet := c.OIDCIssuer != "" || c.OIDCAudience != "" || c.OIDCJWKSURL != ""
	if oidcSet && (c.OIDCIssuer == "" || c.OIDCAudience == "" || c.OIDCJWKSURL == "") {
		return c, nil, errors.New("set all of OIDC_ISSUER, OIDC_AUDIENCE and OIDC_JWKS_URL, or none")
	}
	if !oidcSet && !c.DevAuth {
		return c, nil, errors.New("no identity provider: set the OIDC_* variables, or DEV_AUTH=1 for a local demo")
	}
	if c.DevAuth {
		if c.Env != "development" {
			return c, nil, errors.New("DEV_AUTH=1 is allowed only when APP_ENV=development")
		}
		warn = append(warn, "DEV_AUTH=1: unsigned dev tokens are accepted. Never use this in a deployment.")
	}

	if s := os.Getenv("CURSOR_SECRET"); s != "" {
		if len(s) < 32 {
			return c, nil, fmt.Errorf("CURSOR_SECRET must be at least 32 characters")
		}
		c.CursorSecret = []byte(s)
	} else {
		if c.Env == "production" {
			return c, nil, errors.New("CURSOR_SECRET must be set in production")
		}
		c.CursorSecret = make([]byte, 32)
		if _, err := rand.Read(c.CursorSecret); err != nil {
			return c, nil, fmt.Errorf("generate CURSOR_SECRET: %w", err)
		}
		warn = append(warn, "CURSOR_SECRET is not set: cursors stop working at restart, and differ between instances.")
	}
	if s := os.Getenv("CONTENT_TOKEN_SECRET"); s != "" {
		if len(s) < 32 {
			return c, nil, fmt.Errorf("CONTENT_TOKEN_SECRET must be at least 32 characters")
		}
		c.ContentSecret = []byte(s)
	} else {
		if c.Env == "production" {
			return c, nil, errors.New("CONTENT_TOKEN_SECRET must be set in production")
		}
		c.ContentSecret = make([]byte, 32)
		if _, err := rand.Read(c.ContentSecret); err != nil {
			return c, nil, fmt.Errorf("generate CONTENT_TOKEN_SECRET: %w", err)
		}
		warn = append(warn, "CONTENT_TOKEN_SECRET is not set: the content host cannot check start URLs.")
	}
	if c.ContentBaseURL == "" {
		c.ContentBaseURL = "http://localhost:8081"
		warn = append(warn, "CONTENT_BASE_URL is not set: gated items point to http://localhost:8081.")
	}
	if c.ServiceTokens == "" {
		warn = append(warn, "SERVICE_TOKENS is not set: the internal calls refuse every service.")
	}
	if c.ForumURL != "" && c.ForumCallbackToken == "" {
		warn = append(warn, "FORUM_URL is set without FORUM_CALLBACK_TOKEN: rejection staff notes will not be sent to the forum.")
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

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if value := strings.TrimSpace(part); value != "" {
			out = append(out, value)
		}
	}
	return out
}
