// Package enrolments serves enrolment and withdrawal (commons docs/api.md
// flow 4 and section 5.7).
package enrolments

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves enrolments.
type Handlers struct {
	Pool        *pgxpool.Pool
	Pager       *web.Pager
	Log         *slog.Logger
	UploadStore uploads.Store
}

type progressSummary struct {
	Done       int `json:"done"`
	InProgress int `json:"in_progress"`
	Total      int `json:"total"`
}

// enrolmentJSON is the Enrolment object of api.md section 3.
type enrolmentJSON struct {
	ID              string            `json:"id"`
	User            catalogue.UserRef `json:"user"`
	Run             catalogue.RunRef  `json:"run"`
	Status          string            `json:"status"`
	EnrolledAt      ist.Time          `json:"enrolled_at"`
	JoinedRev       *int              `json:"joined_rev"`
	Source          string            `json:"source"`
	ProgressSummary progressSummary   `json:"progress_summary"`
	CreatedAt       ist.Time          `json:"created_at"`
	UpdatedAt       ist.Time          `json:"updated_at"`

	createdAt time.Time
}

// The progress summary counts the items of the current revision that are not
// hidden in its manifest, the same ones that complete an Enrolment.
const enrolmentSelect = `
	SELECT e.id, e.user_id, ru.id, c.code || '-' || ru.code, ru.name, e.status, e.enrolled_at,
	       e.joined_rev, e.source, e.created_at, e.updated_at,
	       s.done, s.in_progress, s.total
	  FROM enrolment e
	  JOIN run ru ON ru.id = e.run_id
	  JOIN course c ON c.id = ru.course_id
	 CROSS JOIN LATERAL (
	       SELECT count(*) AS total,
	              count(*) FILTER (WHERE p.state = 'done') AS done,
	              count(*) FILTER (WHERE p.state = 'in_progress') AS in_progress
	         FROM jsonb_path_query(ru.revisions -> (ru.current_rev - 1), '$.item_ids[*]') AS i
	         LEFT JOIN progress p ON p.enrolment_id = e.id AND p.item_id = i #>> '{}'
	        WHERE NOT EXISTS (
	              SELECT 1 FROM jsonb_path_query(ru.revisions -> (ru.current_rev - 1), '$.manifest.items[*]') AS x
	               WHERE coalesce(nullif(x ->> 'item_id', ''), x ->> 'id') = i #>> '{}'
	                 AND (x -> 'hidden' = 'true' OR x #> '{flags,hidden}' = 'true'))) s`

func scan(row pgx.Row) (*enrolmentJSON, error) {
	var e enrolmentJSON
	var enrolled, updated time.Time
	err := row.Scan(&e.ID, &e.User.ID, &e.Run.ID, &e.Run.Short, &e.Run.Name, &e.Status, &enrolled,
		&e.JoinedRev, &e.Source, &e.createdAt, &updated,
		&e.ProgressSummary.Done, &e.ProgressSummary.InProgress, &e.ProgressSummary.Total)
	if err != nil {
		return nil, err
	}
	e.EnrolledAt, e.CreatedAt, e.UpdatedAt = ist.Of(enrolled), ist.Of(e.createdAt), ist.Of(updated)
	return &e, nil
}

func byID(ctx context.Context, q db.Q, id string) (*enrolmentJSON, error) {
	return scan(q.QueryRow(ctx, enrolmentSelect+` WHERE e.id = $1`, id))
}

// Enrol is POST /runs/{run}/enrolments, no body (flow 4). In one
// transaction: check the window, capacity and any active Enrolment; create
// or reactivate the Enrolment; create the learner grant; write AuditEvents.
// 201 for a first enrolment, 200 for a reactivation.
func (h *Handlers) Enrol(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	if _, err := web.ReadBody(r, &struct{}{}, true, web.MediaJSON); err != nil {
		return err
	}

	var enrolmentID string
	reactivated := false
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		// Step 2. enrol_self locks the Run itself, so the seat count cannot race.
		run, err := catalogue.VisibleRun(ctx, tx, caller.ID, r.PathValue("run"), false)
		if err != nil {
			return err
		}
		now := time.Now()
		open := run.EnrolOpensAt != nil && run.EnrolClosesAt != nil &&
			!now.Before(*run.EnrolOpensAt) && now.Before(*run.EnrolClosesAt)
		// The window decides, not the status, among scheduled, enrolling and
		// running (api.md section 7, item 11).
		switch run.Status {
		case "scheduled", "enrolling", "running":
		default:
			open = false
		}
		if !open {
			p := web.Problem(web.EnrolmentClosed, "This run is not taking enrolments now.")
			if run.EnrolOpensAt != nil {
				p.With("enrol_opens_at", ist.Format(*run.EnrolOpensAt))
			}
			if run.EnrolClosesAt != nil {
				p.With("enrol_closes_at", ist.Format(*run.EnrolClosesAt))
			}
			return p
		}

		// Steps 3 to 7 are Core's enrol_self: it locks the Run, checks the
		// window, an active Enrolment (before capacity, so a learner already
		// in a full Run hears the more useful answer) and the seats, makes or
		// reactivates the Enrolment, gives the learner grant and writes the
		// AuditEvents. The window was checked above only for a fuller answer.
		err = tx.QueryRow(ctx, `
			SELECT enrolment_id, reactivated FROM enrol_self($1, nullif($2, '')::inet, nullif($3, ''))`,
			run.ID, web.ClientIP(ctx), web.RequestID(ctx)).Scan(&enrolmentID, &reactivated)
		if msg, detail, ok := db.Raised(err); ok && msg == "already-enrolled" {
			return web.Problem(web.AlreadyEnrolled, "You are already enrolled in this run.").
				With("enrolment", map[string]string{"id": detail, "href": "/api/v1/enrolments/" + detail})
		}
		return err
	})
	if err != nil {
		return err
	}
	if caller.IsMinor != nil && *caller.IsMinor {
		// Flow 4, Minors: tell the guardian after the transaction. The email
		// path is not designed yet (audit finding C-09).
		h.Log.InfoContext(ctx, "minor enrolled; guardian message not sent (not built yet)", "enrolment", enrolmentID)
	}

	e, err := byID(ctx, h.Pool, enrolmentID)
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if reactivated {
		status = http.StatusOK
	} else {
		w.Header().Set("Location", "/api/v1/enrolments/"+e.ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, status, e)
}

// owned finds the caller's own Enrolment. Someone else's is 404, so it is
// not revealed (api.md section 1, 404 versus 403).
func owned(ctx context.Context, q db.Q, id, userID string) (*enrolmentJSON, error) {
	if !catalogue.IsUUID(id) {
		return nil, web.Problem(web.NotFound, "No such enrolment.")
	}
	e, err := byID(ctx, q, id)
	if db.NotFound(err) || (err == nil && e.User.ID != userID) {
		return nil, web.Problem(web.NotFound, "No such enrolment.")
	}
	return e, err
}

// Get is GET /enrolments/{id}. Owner only.
func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	e, err := owned(r.Context(), h.Pool, r.PathValue("id"), auth.Caller(r.Context()).User.ID)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, e)
}

// Withdraw is POST /enrolments/{id}/withdraw (flow 4). In one transaction:
// status withdrawn, the learner grant ends (valid_to = now), AuditEvents.
// Progress stays. The User keeps what run_auditor allows.
func (h *Handlers) Withdraw(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	if _, err := web.ReadBody(r, &struct{}{}, true, web.MediaJSON); err != nil {
		return err
	}
	id := r.PathValue("id")
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		e, err := owned(ctx, tx, id, caller.ID)
		if err != nil {
			return err
		}
		// Core's withdraw_self ends the Enrolment and the learner grant, and
		// writes the AuditEvents. It refuses an Enrolment that is not active.
		_, err = tx.Exec(ctx, `SELECT withdraw_self($1, nullif($2, '')::inet, nullif($3, ''))`,
			e.ID, web.ClientIP(ctx), web.RequestID(ctx))
		if msg, _, ok := db.Raised(err); ok && msg == "invalid-transition" {
			return web.Problem(web.InvalidTransition, "Only an active enrolment can be withdrawn. This one is "+e.Status+".")
		}
		return err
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

// ListMine is GET /users/me/enrolments: the caller's Enrolments, newest
// first, paged.
func (h *Handlers) ListMine(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "my-enrolments|"+caller.ID, max)
	if err != nil {
		return err
	}
	args := []any{caller.ID, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		cond = " AND (e.created_at, e.id::text) < ($3, $4)"
	}
	rows, err := h.Pool.Query(ctx, enrolmentSelect+` WHERE e.user_id = $1`+cond+`
		 ORDER BY e.created_at DESC, e.id::text DESC LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []*enrolmentJSON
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
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(e *enrolmentJSON) []string {
		return []string{e.createdAt.Format(time.RFC3339Nano), e.ID}
	}))
}
