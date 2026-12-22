package users

import (
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type consentJSON struct {
	ID            string   `json:"id"`
	Purpose       string   `json:"purpose"`
	Action        string   `json:"action"`
	NoticeVersion string   `json:"notice_version"`
	NoticeSHA256  string   `json:"notice_sha256"`
	Source        string   `json:"source"`
	CreatedAt     ist.Time `json:"created_at"`
}

// ListConsents is GET /users/me/consents (api.md section 5.1):
// Returns {state, items, next_cursor}. The cursor pages items only;
// state is always the whole current state per purpose.
func (h *Handlers) ListConsents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	bind := "GET /users/me/consents:" + caller.User.ID
	pg, err := h.Pager.Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}

	// 1. Current state per purpose (latest row per purpose), always whole.
	stateRows, err := h.Pool.Query(ctx, `
		SELECT DISTINCT ON (purpose)
		       id, purpose, action, notice_version, notice_sha256, source, created_at
		  FROM consent
		 WHERE user_id = $1
		 ORDER BY purpose, created_at DESC, id DESC`, caller.User.ID)
	if err != nil {
		return err
	}
	defer stateRows.Close()

	state := map[string]consentJSON{}
	for stateRows.Next() {
		var c consentJSON
		var created time.Time
		if err := stateRows.Scan(&c.ID, &c.Purpose, &c.Action, &c.NoticeVersion, &c.NoticeSHA256, &c.Source, &created); err != nil {
			return err
		}
		c.CreatedAt = ist.Of(created)
		state[c.Purpose] = c
	}
	if err := stateRows.Err(); err != nil {
		return err
	}

	// 2. Paginated history ledger, newest first.
	var rows pgx.Rows
	if len(pg.After) == 2 {
		curTime, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		rows, err = h.Pool.Query(ctx, `
			SELECT id, purpose, action, notice_version, notice_sha256, source, created_at
			  FROM consent
			 WHERE user_id = $1
			   AND (created_at, id) < ($2, $3)
			 ORDER BY created_at DESC, id DESC
			 LIMIT $4`, caller.User.ID, curTime, pg.After[1], pg.Limit+1)
		if err != nil {
			return err
		}
	} else {
		rows, err = h.Pool.Query(ctx, `
			SELECT id, purpose, action, notice_version, notice_sha256, source, created_at
			  FROM consent
			 WHERE user_id = $1
			 ORDER BY created_at DESC, id DESC
			 LIMIT $2`, caller.User.ID, pg.Limit+1)
		if err != nil {
			return err
		}
	}
	defer rows.Close()

	type consentRow struct {
		consentJSON
		sortTime time.Time
	}
	items := []consentRow{}
	for rows.Next() {
		var cr consentRow
		var created time.Time
		if err := rows.Scan(&cr.ID, &cr.Purpose, &cr.Action, &cr.NoticeVersion, &cr.NoticeSHA256, &cr.Source, &created); err != nil {
			return err
		}
		cr.sortTime = created
		cr.CreatedAt = ist.Of(created)
		items = append(items, cr)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	out := web.Finish(h.Pager, pg, items, func(cr consentRow) []string {
		return []string{cr.sortTime.UTC().Format(time.RFC3339Nano), cr.ID}
	})

	result := make([]consentJSON, len(out.Items))
	for i, cr := range out.Items {
		result[i] = cr.consentJSON
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"state":       state,
		"items":       result,
		"next_cursor": out.NextCursor,
	})
}

// CreateConsent is POST /users/me/consents (api.md section 5.1):
// Appends one consent row. The notice must be the current one for the purpose,
// else 422. Withdrawing platform_use here is 422 (it is erasure). Returns 201,
// no Location header.
func (h *Handlers) CreateConsent(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	var req consentReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}

	var errs []web.FieldError
	if req.Action != "grant" && req.Action != "withdraw" {
		errs = append(errs, web.FieldError{Pointer: "/action", Message: "grant or withdraw."})
	}
	if req.Purpose == "platform_use" && req.Action == "withdraw" {
		errs = append(errs, web.FieldError{Pointer: "/action", Message: "Withdrawing platform_use requires account erasure (POST /users/me/erasure)."})
	}

	offered, err := settings.ConsentNotices(ctx, h.Pool)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(offered, func(n settings.ConsentNotice) bool {
		return n.Purpose == req.Purpose && n.NoticeVersion == req.NoticeVersion && n.NoticeSHA256 == req.NoticeSHA256
	}) {
		errs = append(errs, web.FieldError{Pointer: "/notice_version", Message: "Not the current notice offered by the server for this purpose."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var out consentJSON
	source := consentSource(caller.Claims.ClientID)
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var created time.Time
		if err := tx.QueryRow(ctx, `
			INSERT INTO consent (user_id, notice_version, notice_sha256, purpose, action, source)
			VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING id, purpose, action, notice_version, notice_sha256, source, created_at`,
			caller.User.ID, req.NoticeVersion, req.NoticeSHA256, req.Purpose, req.Action, source,
		).Scan(&out.ID, &out.Purpose, &out.Action, &out.NoticeVersion, &out.NoticeSHA256, &out.Source, &created); err != nil {
			return err
		}
		out.CreatedAt = ist.Of(created)

		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     "consent." + req.Action,
			ObjectType: "consent",
			ObjectID:   out.ID,
			Detail:     map[string]any{"purpose": req.Purpose, "notice_version": req.NoticeVersion},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, out)
}