package enrolments

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type progressJSON struct {
	ItemID       string   `json:"item_id"`
	State        string   `json:"state"`
	LastPosition *int     `json:"last_position"`
	UpdatedAt    ist.Time `json:"updated_at"`
	updated      time.Time
}

func readProgress(ctx context.Context, q db.Q, enrolmentID string) ([]*progressJSON, error) {
	rows, err := q.Query(ctx, `SELECT item_id, state, last_position, updated_at FROM progress WHERE enrolment_id=$1 ORDER BY item_id`, enrolmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*progressJSON{}
	for rows.Next() {
		var p progressJSON
		if err := rows.Scan(&p.ItemID, &p.State, &p.LastPosition, &p.updated); err != nil {
			return nil, err
		}
		p.UpdatedAt = ist.Of(p.updated)
		out = append(out, &p)
	}
	return out, rows.Err()
}

// ProgressList is GET /enrolments/{id}/progress.
func (h *Handlers) ProgressList(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	e, err := owned(ctx, h.Pool, r.PathValue("id"), auth.Caller(ctx).User.ID)
	if err != nil {
		return err
	}
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "progress|"+e.ID+"|"+e.User.ID, max)
	if err != nil {
		return err
	}
	args := []any{e.ID, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		args = append(args, pg.After[0])
		cond = ` AND item_id > $3`
	}
	rows, err := h.Pool.Query(ctx, `SELECT item_id, state, last_position, updated_at FROM progress WHERE enrolment_id=$1`+cond+` ORDER BY item_id LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*progressJSON{}
	for rows.Next() {
		p := &progressJSON{}
		if err := rows.Scan(&p.ItemID, &p.State, &p.LastPosition, &p.updated); err != nil {
			return err
		}
		p.UpdatedAt = ist.Of(p.updated)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(p *progressJSON) []string { return []string{p.ItemID} }))
}

// openRun is the Run, unless it is suspended: then 404 to all but staff, and
// no new progress from anyone (api.md flow 5).
func openRun(ctx context.Context, q db.Q, userID, runID string) (*catalogue.Run, error) {
	run, err := catalogue.VisibleRun(ctx, q, userID, runID, false)
	if err == nil && run.Status == "suspended" {
		return nil, web.Problem(web.InvalidTransition, "The run is suspended.")
	}
	return run, err
}

type progressRequest struct {
	State        string `json:"state"`
	LastPosition *int   `json:"last_position"`
}

type revisionForProgress struct {
	ItemIDs  []string `json:"item_ids"`
	Schedule map[string]struct {
		StartsAt *string `json:"starts_at"`
		EndsAt   *string `json:"ends_at"`
	} `json:"schedule"`
	Manifest json.RawMessage `json:"manifest"`
}

// complete ends the Enrolment through Core's complete_self and queues the
// certificate Job, both in tx. The function writes the enrolment.complete
// AuditEvent itself, so callers must not. A learner may not set the status
// directly (rbac's enrolment policy). It refuses an Enrolment that is not
// enrolled, a learner whose access has ended, and a suspended Run, all with the
// same error.
func complete(ctx context.Context, tx pgx.Tx, enrolmentID string) error {
	_, err := tx.Exec(ctx, `SELECT complete_self($1, nullif($2, '')::inet, nullif($3, ''))`,
		enrolmentID, web.ClientIP(ctx), web.RequestID(ctx))
	if msg, _, ok := db.Raised(err); ok && msg == "invalid-transition" {
		return web.Problem(web.InvalidTransition, "Only an enrolled learner can complete this enrolment, and not after their access has ended or while the run is suspended.")
	}
	if err != nil {
		return err
	}
	return jobs.QueueCertificate(ctx, tx, enrolmentID)
}

func hiddenItem(raw json.RawMessage, itemID string) bool {
	var m struct {
		Items []struct {
			ItemID string `json:"item_id"`
			ID     string `json:"id"`
			Hidden bool   `json:"hidden"`
			Flags  struct {
				Hidden bool `json:"hidden"`
			} `json:"flags"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for _, item := range m.Items {
		id := item.ItemID
		if id == "" {
			id = item.ID
		}
		if id == itemID && (item.Hidden || item.Flags.Hidden) {
			return true
		}
	}
	return false
}

func nonHiddenItemIDs(rev revisionForProgress) []string {
	out := make([]string, 0, len(rev.ItemIDs))
	for _, id := range rev.ItemIDs {
		if !hiddenItem(rev.Manifest, id) {
			out = append(out, id)
		}
	}
	return out
}

func currentRevision(ctx context.Context, tx pgx.Tx, enrolmentID string) (string, revisionForProgress, error) {
	var runID string
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT ru.id, ru.revisions -> (ru.current_rev - 1) FROM enrolment e JOIN run ru ON ru.id=e.run_id WHERE e.id=$1 FOR SHARE OF ru`, enrolmentID).Scan(&runID, &raw)
	var rev revisionForProgress
	if err == nil {
		err = json.Unmarshal(raw, &rev)
	}
	return runID, rev, err
}

// ProgressPut records forward-only progress and checks flow 3's enrolled read
// gate before writing. The shared Run lock serializes this with revision appends.
func (h *Handlers) ProgressPut(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req progressRequest
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.State != "not_started" && req.State != "in_progress" && req.State != "done" {
		return web.InvalidField("/state", "state must be not_started, in_progress or done.")
	}
	if req.LastPosition != nil && (*req.LastPosition < 0 || *req.LastPosition > math.MaxInt32) {
		return web.InvalidField("/last_position", "last_position must be from 0 to %d.", math.MaxInt32)
	}
	enrolID := r.PathValue("id")
	itemID := r.PathValue("item_id")
	if !catalogue.IsUUID(enrolID) {
		return web.Problem(web.NotFound, "No such enrolment.")
	}
	var out *progressJSON
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		e, err := owned(ctx, tx, enrolID, caller.ID)
		if err != nil {
			return err
		}
		runID, rev, err := currentRevision(ctx, tx, e.ID)
		if err != nil {
			return err
		}
		run, err := openRun(ctx, tx, caller.ID, runID)
		if err != nil {
			return err
		}
		decision, item, err := access.CanReadItem(ctx, tx, caller.ID, run, itemID)
		if err != nil {
			return err
		}
		// Hidden items take no progress, even from a Run writer whom
		// the decision table would otherwise allow.
		if (item != nil && item.Flags.Hidden) || hiddenItem(rev.Manifest, itemID) {
			return web.Problem(web.NotFound, "No such item.")
		}
		if !decision.Found {
			return web.Problem(web.NotFound, "No such item.")
		}
		if !decision.Allowed() {
			return decision.Problem()
		}
		// Lock the Enrolment, after the Run as Core's functions do. Of two
		// requests that finish the last items together, the second then sees
		// the first one's progress and status.
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM enrolment WHERE id=$1 FOR UPDATE`, e.ID).Scan(&status); err != nil {
			return err
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT state FROM progress WHERE enrolment_id=$1 AND item_id=$2 FOR UPDATE`, e.ID, itemID).Scan(&existing)
		if err != nil && !db.NotFound(err) {
			return err
		}
		if db.NotFound(err) || progressRank(req.State) >= progressRank(existing) {
			_, err = tx.Exec(ctx, `INSERT INTO progress (enrolment_id,item_id,state,last_position) VALUES ($1,$2,$3,$4)
				ON CONFLICT (enrolment_id,item_id) DO UPDATE SET state=EXCLUDED.state,last_position=EXCLUDED.last_position`, e.ID, itemID, req.State, req.LastPosition)
			if err != nil {
				return err
			}
		}
		var outItem, outState string
		var outPos *int
		var outUpdated time.Time
		if err := tx.QueryRow(ctx, `SELECT item_id,state,last_position,updated_at FROM progress WHERE enrolment_id=$1 AND item_id=$2`, e.ID, itemID).Scan(&outItem, &outState, &outPos, &outUpdated); err != nil {
			return err
		}
		out = &progressJSON{ItemID: outItem, State: outState, LastPosition: outPos, updated: outUpdated, UpdatedAt: ist.Of(outUpdated)}
		if status == "enrolled" {
			var done int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM jsonb_array_elements_text($2::jsonb) i(item_id) WHERE NOT EXISTS (SELECT 1 FROM progress p WHERE p.enrolment_id=$1 AND p.item_id=i.item_id AND p.state='done')`, e.ID, mustJSON(nonHiddenItemIDs(rev))).Scan(&done); err != nil {
				return err
			}
			if done == 0 {
				return complete(ctx, tx, e.ID)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, out)
}

func progressRank(s string) int {
	switch s {
	case "not_started":
		return 0
	case "in_progress":
		return 1
	case "done":
		return 2
	}
	return -1
}
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// Complete is POST /enrolments/{id}/complete.
func (h *Handlers) Complete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req struct {
		MarkItemsDone bool `json:"mark_items_done"`
	}
	if _, err := web.ReadBody(r, &req, true, web.MediaJSON); err != nil {
		return err
	}
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such enrolment.")
	}
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		e, err := owned(ctx, tx, id, caller.ID)
		if err != nil {
			return err
		}
		// complete_self checks this again under its locks. Here it only gives
		// the refusal before any progress is written.
		if e.Status == "removed" {
			return web.Problem(web.InvalidTransition, "Your access to this run has ended, so you cannot complete this enrolment.")
		}
		if e.Status != "enrolled" {
			return web.Problem(web.InvalidTransition, "Only an enrolled learner can complete this enrolment.")
		}
		if _, err := openRun(ctx, tx, caller.ID, e.Run.ID); err != nil {
			return err
		}
		if req.MarkItemsDone {
			_, rev, err := currentRevision(ctx, tx, e.ID)
			if err != nil {
				return err
			}
			// Lock the Enrolment before its progress, as ProgressPut does. In the
			// other order, the two could wait for each other.
			if _, err := tx.Exec(ctx, `SELECT 1 FROM enrolment WHERE id=$1 FOR UPDATE`, e.ID); err != nil {
				return err
			}
			for _, itemID := range rev.ItemIDs {
				if !hiddenItem(rev.Manifest, itemID) {
					if _, err := tx.Exec(ctx, `INSERT INTO progress (enrolment_id,item_id,state) VALUES ($1,$2,'done') ON CONFLICT (enrolment_id,item_id) DO UPDATE SET state='done'`, e.ID, itemID); err != nil {
						return err
					}
				}
			}
		}
		return complete(ctx, tx, e.ID)
	})
	if err != nil {
		return err
	}
	e, err := byID(ctx, h.Pool, id)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, e)
}

// ListCompleted is GET /users/me/completed-courses. Certified enrolments are
// intentionally excluded from this collection.
func (h *Handlers) ListCompleted(w http.ResponseWriter, r *http.Request) error {
	return h.listMineByStatus(w, r, "completed", "my-completed-courses")
}

// ListWithdrawals is GET /users/me/withdrawals.
func (h *Handlers) ListWithdrawals(w http.ResponseWriter, r *http.Request) error {
	return h.listMineByStatus(w, r, "withdrawn", "my-withdrawals")
}

func (h *Handlers) listMineByStatus(w http.ResponseWriter, r *http.Request, status, bind string) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, bind+"|"+caller.ID, max)
	if err != nil {
		return err
	}
	args := []any{caller.ID, status, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		cond = " AND (e.created_at,e.id::text)<($4,$5)"
	}
	rows, err := h.Pool.Query(ctx, enrolmentSelect+` WHERE e.user_id=$1 AND e.status=$2`+cond+` ORDER BY e.created_at DESC,e.id::text DESC LIMIT $3`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*enrolmentJSON{}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(e *enrolmentJSON) []string { return []string{e.createdAt.Format(time.RFC3339Nano), e.ID} }))
}
