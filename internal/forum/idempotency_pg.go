package forum

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGIdempotencyStore persists caller-scoped Idempotency-Key records in the
// forum_idempotency_key table (added by 20261227000100_hardening.sql).
// It is safe for multi-replica deployments and process restarts.
type PGIdempotencyStore struct {
	Pool *pgxpool.Pool
}

func NewPGIdempotencyStore(pool *pgxpool.Pool) *PGIdempotencyStore {
	return &PGIdempotencyStore{Pool: pool}
}

func scopeUserID(scopeKey string) *string {
	prefix, _, ok := strings.Cut(scopeKey, ":")
	if ok && isUUID(prefix) {
		id := strings.ToLower(prefix)
		return &id
	}
	return nil
}

func (p *PGIdempotencyStore) withScope(ctx context.Context, scopeKey string, fn func(pgx.Tx) error) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if uid := scopeUserID(scopeKey); uid != nil {
		if _, err := tx.Exec(ctx, `SELECT set_config('forum.user_id', $1, true)`, *uid); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGIdempotencyStore) Claim(ctx context.Context, scopeKey, requestHash string) (bool, *SavedResponse, bool, bool, error) {
	var claimed bool
	var existing *SavedResponse
	var mismatch, inProgress bool
	err := p.withScope(ctx, scopeKey, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM forum_idempotency_key WHERE scope_key = $1 AND expires_at < now()`, scopeKey); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO forum_idempotency_key (scope_key, user_id, request_sha256)
			VALUES ($1, $2::uuid, $3)
			ON CONFLICT (scope_key) DO NOTHING`, scopeKey, scopeUserID(scopeKey), requestHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			claimed = true
			return nil
		}
		var storedHash string
		var status *int
		var headers, body []byte
		err = tx.QueryRow(ctx, `
			SELECT request_sha256, response_status, response_headers, response_body
			  FROM forum_idempotency_key
			 WHERE scope_key = $1`, scopeKey).Scan(&storedHash, &status, &headers, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			inProgress = true
			return nil
		}
		if err != nil {
			return err
		}
		if storedHash != requestHash {
			mismatch = true
			return nil
		}
		if status == nil {
			inProgress = true
			return nil
		}
		h := http.Header{}
		var m map[string]string
		if json.Unmarshal(headers, &m) == nil {
			for k, v := range m {
				h.Set(k, v)
			}
		}
		var out []byte
		if len(body) > 0 && string(body) != "null" {
			out = append(body, '\n')
		}
		existing = &SavedResponse{Status: *status, Headers: h, Body: out}
		return nil
	})
	return claimed, existing, mismatch, inProgress, err
}

func (p *PGIdempotencyStore) Save(ctx context.Context, scopeKey string, resp SavedResponse) error {
	h := map[string]string{}
	for _, k := range replayHeaders {
		if v := resp.Headers.Get(k); v != "" {
			h[k] = v
		}
	}
	hb, _ := json.Marshal(h)
	var body any
	if trimmed := strings.TrimSpace(string(resp.Body)); trimmed != "" && json.Valid([]byte(trimmed)) {
		body = json.RawMessage(trimmed)
	}
	return p.withScope(ctx, scopeKey, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE forum_idempotency_key
			   SET response_status = $2, response_headers = $3, response_body = $4
			 WHERE scope_key = $1`, scopeKey, resp.Status, hb, body)
		return err
	})
}

func (p *PGIdempotencyStore) Release(ctx context.Context, scopeKey string) error {
	return p.withScope(ctx, scopeKey, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM forum_idempotency_key WHERE scope_key = $1`, scopeKey)
		return err
	})
}
