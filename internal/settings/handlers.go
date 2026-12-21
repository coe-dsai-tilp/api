package settings

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct{ Pool *pgxpool.Pool }
type Setting struct {
	ID        string          `json:"id"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt ist.Time        `json:"updated_at"`
	updated   time.Time
}

func (h *Handlers) authorize(ctx context.Context) error {
	p := auth.Caller(ctx)
	if p == nil {
		return web.Problem(web.Unauthenticated, "Sign in to use settings.")
	}
	ok, err := authz.Allowed(ctx, h.Pool, p.User.ID, "setting.update", []authz.Scope{authz.Platform})
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "setting.update is required.")
	}
	return nil
}
func (h *Handlers) GetAll(w http.ResponseWriter, r *http.Request) error {
	if err := h.authorize(r.Context()); err != nil {
		return err
	}
	rows, err := h.Pool.Query(r.Context(), `SELECT id,key,value,updated_at FROM platform_setting ORDER BY key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := []Setting{}
	for rows.Next() {
		var s Setting
		if err := rows.Scan(&s.ID, &s.Key, &s.Value, &s.updated); err != nil {
			return err
		}
		s.UpdatedAt = ist.Of(s.updated)
		items = append(items, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}
func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	if err := h.authorize(r.Context()); err != nil {
		return err
	}
	s, err := h.read(r.Context(), r.PathValue("key"), h.Pool)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such setting.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(s.ID, s.updated))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, s)
}
func (h *Handlers) read(ctx context.Context, key string, q db.Q) (*Setting, error) {
	var s Setting
	err := q.QueryRow(ctx, `SELECT id,key,value,updated_at FROM platform_setting WHERE key=$1`, key).Scan(&s.ID, &s.Key, &s.Value, &s.updated)
	if err == nil {
		s.UpdatedAt = ist.Of(s.updated)
	}
	return &s, err
}
func (h *Handlers) Put(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := h.authorize(ctx); err != nil {
		return err
	}
	var req struct {
		Value json.RawMessage `json:"value"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	key := r.PathValue("key")
	if err := validateSetting(key, req.Value); err != nil {
		return err
	}
	var s *Setting
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		old, err := h.read(ctx, key, tx)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such setting.")
		}
		if err != nil {
			return err
		}
		if err := web.CheckIfMatch(r, web.ETag(old.ID, old.updated)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_setting SET value=$2::jsonb WHERE key=$1`, key, req.Value); err != nil {
			return err
		}
		s, err = h.read(ctx, key, tx)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: auth.Caller(ctx).User.ID, Action: "setting.update", ObjectType: "setting", ObjectID: s.ID, Detail: map[string]any{"key": key, "old": json.RawMessage(old.Value), "new": json.RawMessage(s.Value)}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(s.ID, s.updated))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, s)
}

func validateSetting(key string, value json.RawMessage) error {
	var number int
	switch key {
	case "page_size_max":
		if json.Unmarshal(value, &number) != nil || number < 1 || number > 100 {
			return web.InvalidField("/value", "page_size_max must be an integer from 1 through 100.")
		}
	case "upload_max_bytes":
		var n int64
		if json.Unmarshal(value, &n) != nil || n < 1 {
			return web.InvalidField("/value", "upload_max_bytes must be a positive integer.")
		}
	case "upload_part_size":
		if json.Unmarshal(value, &number) != nil || number < 5<<20 {
			return web.InvalidField("/value", "upload_part_size must be at least 5 MiB.")
		}
	case "upload_expiry", "onboarding_window", "erasure_grace_period":
		var s string
		if json.Unmarshal(value, &s) != nil || !regexp.MustCompile(`^P(?:\d+D)?(?:T(?:\d+H)?(?:\d+M)?(?:\d+S)?)?$`).MatchString(s) {
			return web.InvalidField("/value", "value must be an ISO 8601 duration.")
		}
	case "email_pattern":
		var s string
		if json.Unmarshal(value, &s) != nil {
			return web.InvalidField("/value", "email_pattern must be a regular expression string.")
		}
		if s != "" {
			if _, err := regexp.Compile(s); err != nil {
				return web.InvalidField("/value", "email_pattern is not a valid regular expression.")
			}
		}
	default:
		if !json.Valid(value) {
			return web.InvalidField("/value", "value must be valid JSON.")
		}
	}
	return nil
}
