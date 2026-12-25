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

	"github.com/coe-dsai-tilp/api/internal/audit"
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

// Active statuses hold a seat and a learner grant.
var activeStatuses = []string{"enrolled", "completed"}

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

// total counts the items of the current revision. Items hidden in the
// manifest should not count; manifests are not built yet, so all do.
const enrolmentSelect = `
	SELECT e.id, e.user_id, ru.id, c.code || '-' || ru.code, ru.name, e.status, e.enrolled_at,
	       e.joined_rev, e.source, e.created_at, e.updated_at,
	       (SELECT count(*) FROM progress p WHERE p.enrolment_id = e.id AND p.state = 'done'),
	       (SELECT count(*) FROM progress p WHERE p.enrolment_id = e.id AND p.state = 'in_progress'),
	       coalesce(jsonb_array_length(ru.revisions -> (ru.current_rev - 1) -> 'item_ids'), 0)
	  FROM enrolment e
	  JOIN run ru ON ru.id = e.run_id
	  JOIN course c ON c.id = ru.course_id`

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
		// Step 2. Locking the Run row serialises enrolments in it, so the
		// capacity check cannot race.
		run, err := catalogue.VisibleRun(ctx, tx, caller.ID, r.PathValue("run"), true)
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

		// Step 4 before 3, so a learner already in a full Run hears the
		// more useful answer.
		var existingID, existingStatus string
		err = tx.QueryRow(ctx, `SELECT id, status FROM enrolment WHERE user_id = $1 AND run_id = $2 FOR UPDATE`,
			caller.ID, run.ID).Scan(&existingID, &existingStatus)
		if err != nil && !db.NotFound(err) {
			return err
		}
		if existingStatus == "enrolled" || existingStatus == "completed" {
			return web.Problem(web.AlreadyEnrolled, "You are already enrolled in this run.").
				With("enrolment", map[string]string{"id": existingID, "href": "/api/v1/enrolments/" + existingID})
		}

		// Step 3.
		if run.Capacity != nil {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM enrolment WHERE run_id = $1 AND status = ANY($2)`,
				run.ID, activeStatuses).Scan(&n); err != nil {
				return err
			}
			if n >= *run.Capacity {
				return web.Problem(web.RunFull, "This run has reached its capacity.")
			}
		}

		// Step 5. (user_id, run_id) is unique, so a withdrawn or removed
		// Enrolment is reactivated: same row, progress kept.
		action := "enrolment.create"
		if existingID == "" {
			err = tx.QueryRow(ctx, `
				INSERT INTO enrolment (user_id, run_id, joined_rev, status, source)
				VALUES ($1, $2, $3, 'enrolled', 'self') RETURNING id`,
				caller.ID, run.ID, run.CurrentRev).Scan(&enrolmentID)
		} else {
			reactivated, action, enrolmentID = true, "enrolment.reactivate", existingID
			_, err = tx.Exec(ctx, `
				UPDATE enrolment SET status = 'enrolled', enrolled_at = now(), joined_rev = $2, source = 'self'
				 WHERE id = $1`, existingID, run.CurrentRev)
		}
		if db.IsUniqueViolation(err) {
			// A concurrent enrolment of the same User in this Run won.
			return web.Problem(web.AlreadyEnrolled, "You are already enrolled in this run.")
		}
		if err != nil {
			return err
		}

		// Step 6. granted_by is the User themselves _(assumed)_.
		var grantID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, granted_by)
			SELECT $1, id, 'run', $2, $1 FROM role WHERE name = 'learner'
			RETURNING id`, caller.ID, run.ID).Scan(&grantID); err != nil {
			return err
		}

		// Step 7.
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: action, ObjectType: "enrolment", ObjectID: enrolmentID,
			OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"source": "self"},
		}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "role.grant", ObjectType: "role_grant", ObjectID: grantID,
			OrgID: run.OrgID, RunID: run.ID,
			Detail: map[string]any{"role": "learner", "scope_type": "run", "user": caller.ID},
		})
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
		var status, runID, orgID string
		if err := tx.QueryRow(ctx, `
			SELECT e.status, e.run_id, ru.org_id FROM enrolment e JOIN run ru ON ru.id = e.run_id
			 WHERE e.id = $1 FOR UPDATE OF e`, e.ID).Scan(&status, &runID, &orgID); err != nil {
			return err
		}
		if status != "enrolled" && status != "completed" {
			return web.Problem(web.InvalidTransition, "Only an active enrolment can be withdrawn. This one is "+status+".")
		}
		if _, err := tx.Exec(ctx, `UPDATE enrolment SET status = 'withdrawn' WHERE id = $1`, e.ID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			UPDATE role_grant g SET valid_to = greatest(now(), g.valid_from)
			  FROM role r
			 WHERE r.id = g.role_id AND r.name = 'learner'
			   AND g.user_id = $1 AND g.scope_type = 'run' AND g.scope_id = $2
			   AND (g.valid_to IS NULL OR g.valid_to > now())
			RETURNING g.id`, caller.ID, runID)
		if err != nil {
			return err
		}
		var ended []string
		for rows.Next() {
			var gid string
			if err := rows.Scan(&gid); err != nil {
				rows.Close()
				return err
			}
			ended = append(ended, gid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "enrolment.withdraw", ObjectType: "enrolment", ObjectID: e.ID,
			OrgID: orgID, RunID: runID, Detail: map[string]any{"from": status},
		}); err != nil {
			return err
		}
		for _, gid := range ended {
			if err := audit.Write(ctx, tx, audit.Event{
				Actor: caller.ID, Action: "role.revoke", ObjectType: "role_grant", ObjectID: gid,
				OrgID: orgID, RunID: runID, Detail: map[string]any{"role": "learner", "reason": "withdrawn"},
			}); err != nil {
				return err
			}
		}
		return nil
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
