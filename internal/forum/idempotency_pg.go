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
// idempotency_key table of pgdb/src/forum (PK: user_id, key uuid).
// It is safe for multi-replica deployments and process restarts.
type PGIdempotencyStore struct {
	Pool *pgxpool.Pool
}

func NewPGIdempotencyStore(pool *pgxpool.Pool) *PGIdempotencyStore {
	return &PGIdempotencyStore{Pool: pool}
}

func parseScopeKey(scopeKey string) (userID, key string, ok bool) {
	u, k, found := strings.Cut(scopeKey, ":")
	if !found || !isUUID(u) || !isUUID(k) {
		return "", "", false
	}
	return strings.ToLower(u), strings.ToLower(k), true
}

func (p *PGIdempotencyStore) withScope(ctx context.Context, userID string, fn func(pgx.Tx) error) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('forum.user_id', $1, true)`, userID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGIdempotencyStore) Claim(ctx context.Context, scopeKey, requestHash string) (bool, *SavedResponse, bool, bool, error) {
	userID, key, ok := parseScopeKey(scopeKey)
	if !ok {
		return false, nil, false, false, errors.New("idempotency scope key must be user_uuid:key_uuid")
	}
	var claimed bool
	var existing *SavedResponse
	var mismatch, inProgress bool
	err := p.withScope(ctx, userID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id = $1::uuid AND key = $2::uuid AND expires_at < now()`, userID, key); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO idempotency_key (user_id, key, request_sha256)
			VALUES ($1::uuid, $2::uuid, $3)
			ON CONFLICT (user_id, key) DO NOTHING`, userID, key, requestHash)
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
			  FROM idempotency_key
			 WHERE user_id = $1::uuid AND key = $2::uuid`, userID, key).Scan(&storedHash, &status, &headers, &body)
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
	userID, key, ok := parseScopeKey(scopeKey)
	if !ok {
		return errors.New("idempotency scope key must be user_uuid:key_uuid")
	}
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
	return p.withScope(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE idempotency_key
			   SET response_status = $3, response_headers = $4, response_body = $5
			 WHERE user_id = $1::uuid AND key = $2::uuid`, userID, key, resp.Status, hb, body)
		return err
	})
}

func (p *PGIdempotencyStore) Release(ctx context.Context, scopeKey string) error {
	userID, key, ok := parseScopeKey(scopeKey)
	if !ok {
		return nil
	}
	return p.withScope(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id = $1::uuid AND key = $2::uuid`, userID, key)
		return err
	})
}
