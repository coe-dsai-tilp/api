// Package platform serves platform settings and the audit log (commons
// docs/api.md section 5.9).
package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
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

// Handlers serves section 5.9.
type Handlers struct {
	Pool  *pgxpool.Pool
	Pager *web.Pager
}

type userRef struct {
	ID string `json:"id"`
}

// settingJSON is the Setting object (api.md section 3).
type settingJSON struct {
	ID        string          `json:"id"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	UpdatedBy *userRef        `json:"updated_by"`
	CreatedAt ist.Time        `json:"created_at"`
	UpdatedAt ist.Time        `json:"updated_at"`

	updatedAt time.Time
}

const settingSelect = `SELECT id, key, value, updated_by::text, created_at, updated_at FROM platform_setting`

func scanSetting(row pgx.Row) (*settingJSON, error) {
	var s settingJSON
	var by *string
	var created time.Time
	if err := row.Scan(&s.ID, &s.Key, &s.Value, &by, &created, &s.updatedAt); err != nil {
		return nil, err
	}
	if by != nil {
		s.UpdatedBy = &userRef{ID: *by}
	}
	s.CreatedAt, s.UpdatedAt = ist.Of(created), ist.Of(s.updatedAt)
	return &s, nil
}

// requireSettingUpdate checks setting.update at platform scope.
func requireSettingUpdate(ctx context.Context, q db.Q, userID string) error {
	ok, err := authz.Allowed(ctx, q, userID, "setting.update", []authz.Scope{authz.Platform})
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "You may not read or change platform settings.")
	}
	return nil
}

// ListSettings is GET /settings: every stored setting, by key. Not paged.
func (h *Handlers) ListSettings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := requireSettingUpdate(ctx, h.Pool, auth.Caller(ctx).User.ID); err != nil {
		return err
	}
	rows, err := h.Pool.Query(ctx, settingSelect+` ORDER BY key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*settingJSON{}
	for rows.Next() {
		s, err := scanSetting(rows)
		if err != nil {
			return err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

// GetSetting is GET /settings/{key}. A known key that is not set yet, and
// an unknown key, are 404.
func (h *Handlers) GetSetting(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := requireSettingUpdate(ctx, h.Pool, auth.Caller(ctx).User.ID); err != nil {
		return err
	}
	s, err := scanSetting(h.Pool.QueryRow(ctx, settingSelect+` WHERE key = $1`, r.PathValue("key")))
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such setting.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(s.ID, s.updatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, s)
}

type putBody struct {
	Value json.RawMessage `json:"value"`
}

// PutSetting is PUT /settings/{key} with {value}. Validated per key,
// audited with the old and new value, If-Match required. A known key that
// is not stored yet (email_pattern, repo_ssh_url_base, consent_notices,
// erasure_grace_period) is created without If-Match _(assumed: there is no
// ETag to send yet)_.
func (h *Handlers) PutSetting(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	if err := requireSettingUpdate(ctx, h.Pool, caller.ID); err != nil {
		return err
	}
	key := r.PathValue("key")
	check, known := validators[key]
	if !known {
		return web.Problem(web.NotFound, "No such setting.")
	}
	var body putBody
	if _, err := web.ReadBody(r, &body, false, web.MediaJSON); err != nil {
		return err
	}
	if body.Value == nil {
		return web.InvalidField("/value", "Required.")
	}
	if msg := check(body.Value); msg != "" {
		return web.InvalidField("/value", "%s", msg)
	}
	var id string
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := scanSetting(tx.QueryRow(ctx, settingSelect+` WHERE key = $1 FOR UPDATE`, key))
		var old json.RawMessage
		switch {
		case db.NotFound(err):
			if err := tx.QueryRow(ctx, `
				INSERT INTO platform_setting (key, value, updated_by) VALUES ($1, $2, $3) RETURNING id`,
				key, []byte(body.Value), caller.ID).Scan(&id); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.updatedAt)); err != nil {
				return err
			}
			id, old = cur.ID, cur.Value
			if _, err := tx.Exec(ctx, `UPDATE platform_setting SET value = $2, updated_by = $3 WHERE id = $1`,
				id, []byte(body.Value), caller.ID); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "setting.update", ObjectType: "setting", ObjectID: id,
			Detail: map[string]any{"key": key, "old": old, "new": body.Value},
		}); err != nil {
			return err
		}
		if key == "consent_notices" {
			return noticeConsentChange(ctx, tx, old, body.Value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s, err := scanSetting(h.Pool.QueryRow(ctx, settingSelect+` WHERE id = $1`, id))
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(s.ID, s.updatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, s)
}

// noticeConsentChange tells every User of a purpose whose notice changed
// (api.md section 3, Producers: "Change of consent_notices", kind consent).
// The spec sends these through a notice.fanout Job, which Core's job table
// does not have yet, so they are written here _(stop-gap)_.
func noticeConsentChange(ctx context.Context, tx pgx.Tx, oldRaw, newRaw json.RawMessage) error {
	type n struct {
		Purpose       string `json:"purpose"`
		NoticeVersion string `json:"notice_version"`
		NoticeSHA256  string `json:"notice_sha256"`
	}
	index := func(raw json.RawMessage) map[string]bool {
		var list []n
		_ = json.Unmarshal(raw, &list)
		out := map[string]bool{}
		for _, x := range list {
			out[x.Purpose+"|"+x.NoticeVersion+"|"+x.NoticeSHA256] = true
		}
		return out
	}
	before := index(oldRaw)
	var list []n
	_ = json.Unmarshal(newRaw, &list)
	changed := map[string]bool{}
	for _, x := range list {
		if !before[x.Purpose+"|"+x.NoticeVersion+"|"+x.NoticeSHA256] {
			changed[x.Purpose] = true
		}
	}
	purposes := make([]string, 0, len(changed))
	for p := range changed {
		purposes = append(purposes, p)
	}
	sort.Strings(purposes)
	for _, p := range purposes {
		if _, err := tx.Exec(ctx, `
			INSERT INTO notice (user_id, kind, text)
			SELECT id, 'consent', $1 FROM app_user WHERE status <> 'erased'`,
			"The privacy notice for "+p+" changed. Please review it."); err != nil {
			return err
		}
	}
	return nil
}
