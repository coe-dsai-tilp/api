// Package settings reads platform settings (commons docs/data-model.md,
// Platform setting; seeded by src/migrations/..._seed_settings.sql).
package settings

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/coe-dsai-tilp/api/internal/db"
)

// Raw returns the JSON value of a setting, or nil if it is not set.
func Raw(ctx context.Context, q db.Q, key string) (json.RawMessage, error) {
	var v json.RawMessage
	err := q.QueryRow(ctx, `SELECT value FROM platform_setting WHERE key = $1`, key).Scan(&v)
	if db.NotFound(err) {
		return nil, nil
	}
	return v, err
}

// Int returns an integer setting, or def if it is not set or not a number.
func Int(ctx context.Context, q db.Q, key string, def int) (int, error) {
	raw, err := Raw(ctx, q, key)
	if err != nil || raw == nil {
		return def, err
	}
	var n int
	if json.Unmarshal(raw, &n) != nil {
		return def, nil
	}
	return n, nil
}

// EmailPattern returns the email_pattern setting, or nil if it is not set.
// It belongs to a deployment and is not seeded, so an unset pattern allows
// any verified email _(assumed)_.
func EmailPattern(ctx context.Context, q db.Q) (*regexp.Regexp, error) {
	raw, err := Raw(ctx, q, "email_pattern")
	if err != nil || raw == nil {
		return nil, err
	}
	var s string
	if json.Unmarshal(raw, &s) != nil || s == "" {
		return nil, nil
	}
	return regexp.Compile(s)
}

// ConsentNotice is the notice offered for one consent purpose and language
// (api.md section 3, User, onboarding.consent_notices).
type ConsentNotice struct {
	Purpose       string `json:"purpose"`
	Required      bool   `json:"required"`
	Language      string `json:"language"`
	NoticeVersion string `json:"notice_version"`
	NoticeSHA256  string `json:"notice_sha256"`
}

// ConsentNotices returns the consent_notices setting: a JSON array of
// ConsentNotice _(the stored shape is assumed: the API shape)_. It belongs
// to a deployment and is not seeded; unset means an empty list.
func ConsentNotices(ctx context.Context, q db.Q) ([]ConsentNotice, error) {
	out := []ConsentNotice{}
	raw, err := Raw(ctx, q, "consent_notices")
	if err != nil || raw == nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return []ConsentNotice{}, nil
	}
	return out, nil
}
