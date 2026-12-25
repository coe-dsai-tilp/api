package users

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// ListNotices is GET /users/me/notices (api.md section 5.1):
// Lists the caller's notices, newest first, with cursor pagination.
func (h *Handlers) ListNotices(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	bind := "GET /users/me/notices:" + caller.User.ID
	pg, err := h.Pager.Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}

	var rows pgx.Rows
	if len(pg.After) == 2 {
		curTime, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		rows, err = h.Pool.Query(ctx, `
			SELECT id, kind, text, created_at, read_at
			  FROM notice
			 WHERE user_id = $1
			   AND (created_at, id) < ($2, $3)
			 ORDER BY created_at DESC, id DESC
			 LIMIT $4`, caller.User.ID, curTime, pg.After[1], pg.Limit+1)
		if err != nil {
			return err
		}
	} else {
		rows, err = h.Pool.Query(ctx, `
			SELECT id, kind, text, created_at, read_at
			  FROM notice
			 WHERE user_id = $1
			 ORDER BY created_at DESC, id DESC
			 LIMIT $2`, caller.User.ID, pg.Limit+1)
		if err != nil {
			return err
		}
	}
	defer rows.Close()

	type noticeRow struct {
		noticeJSON
		sortTime time.Time
	}
	items := []noticeRow{}
	for rows.Next() {
		var nr noticeRow
		var created time.Time
		var read *time.Time
		if err := rows.Scan(&nr.ID, &nr.Kind, &nr.Text, &created, &read); err != nil {
			return err
		}
		nr.sortTime = created
		nr.CreatedAt = ist.Of(created)
		nr.ReadAt = ist.OfPtr(read)
		items = append(items, nr)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	out := web.Finish(h.Pager, pg, items, func(nr noticeRow) []string {
		return []string{nr.sortTime.UTC().Format(time.RFC3339Nano), nr.ID}
	})

	result := make([]noticeJSON, len(out.Items))
	for i, nr := range out.Items {
		result[i] = nr.noticeJSON
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[noticeJSON]{
		Items:      result,
		NextCursor: out.NextCursor,
	})
}

// MarkNoticeRead is POST /users/me/notices/{id}/read (api.md section 5.1):
// Sets read_at on a notice owned by the caller. Returns 204.
func (h *Handlers) MarkNoticeRead(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	noticeID := r.PathValue("id")
	if !catalogue.IsUUID(noticeID) {
		return web.Problem(web.NotFound, "Notice not found.")
	}

	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		// Core's mark_notice_read finds the Notice by the caller's
		// commons.user_id, so caller.User.ID is not passed.
		var found bool
		if err := tx.QueryRow(ctx, `SELECT mark_notice_read($1)`, noticeID).Scan(&found); err != nil {
			return err
		}
		if !found {
			// Return 404 both when it doesn't exist and when it belongs to someone else.
			return web.Problem(web.NotFound, "Notice not found.")
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
