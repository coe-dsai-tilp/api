// Package config reads the settings of the process from environment variables.
// Issuer and audience are deployment configuration, not API-editable settings
// (api.md section 2, Tokens).
package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"
)

// Config is the process configuration.
type Config struct {
	Addr             string
	DevAuth          bool
	Issuer           string
	Audience         string
	JWKSURL          string
	CursorSecret     []byte
	EmailPattern     *regexp.Regexp
	ClientIPHeader   string
	OnboardingWindow time.Duration

	// Warnings are things main should log at start-up.
	Warnings []string
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Load reads the environment.
//
//	ADDR               listen address, default :8080
//	DEV_AUTH           "1" accepts unsigned dev:<sub> tokens. Local demos only
//	OIDC_ISSUER        expected iss (required unless DEV_AUTH=1)
//	OIDC_AUDIENCE      expected aud (required unless DEV_AUTH=1)
//	OIDC_JWKS_URL      where the issuer's signing keys are (required unless DEV_AUTH=1)
//	CURSOR_SECRET      HMAC secret for pagination cursors; random if unset
//	EMAIL_PATTERN      regexp for allowed emails (the email_pattern setting)
//	CLIENT_IP_HEADER   header that holds the real client IP, e.g. CF-Connecting-IP
//	ONBOARDING_WINDOW  Go duration, default 168h
func Load() (*Config, error) {
	c := &Config{
		Addr:           env("ADDR", ":8080"),
		DevAuth:        os.Getenv("DEV_AUTH") == "1",
		Issuer:         os.Getenv("OIDC_ISSUER"),
		Audience:       os.Getenv("OIDC_AUDIENCE"),
		JWKSURL:        os.Getenv("OIDC_JWKS_URL"),
		ClientIPHeader: os.Getenv("CLIENT_IP_HEADER"),
	}

	if !c.DevAuth {
		var missing []string
		for k, v := range map[string]string{
			"OIDC_ISSUER": c.Issuer, "OIDC_AUDIENCE": c.Audience, "OIDC_JWKS_URL": c.JWKSURL,
		} {
			if v == "" {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("missing %v (or set DEV_AUTH=1 for a local demo)", missing)
		}
	} else {
		c.Warnings = append(c.Warnings, "DEV_AUTH=1: unsigned dev tokens are accepted. Never use this in a deployment.")
	}

	window, err := time.ParseDuration(env("ONBOARDING_WINDOW", "168h"))
	if err != nil {
		return nil, fmt.Errorf("ONBOARDING_WINDOW: %w", err)
	}
	c.OnboardingWindow = window

	if p := os.Getenv("EMAIL_PATTERN"); p != "" {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("EMAIL_PATTERN: %w", err)
		}
		c.EmailPattern = re
	}

	if s := os.Getenv("CURSOR_SECRET"); s != "" {
		c.CursorSecret = []byte(s)
	} else {
		c.CursorSecret = make([]byte, 32)
		if _, err := rand.Read(c.CursorSecret); err != nil {
			return nil, errors.New("cannot make a cursor secret")
		}
		c.Warnings = append(c.Warnings, "CURSOR_SECRET is not set: cursors stop working at restart and across instances.")
	}
	return c, nil
}
