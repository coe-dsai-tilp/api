package users

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/reauth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type erasureReq struct {
	ConfirmIrreversible bool `json:"confirm_irreversible"`
}

// RequestErasure is POST /users/me/erasure (api.md section 5.1):
// Requires {"confirm_irreversible": true} and a recent sign-in (auth_time
// within 300 seconds). Sets status to erasure_pending, inserts a user.erasure
// job, writes an audit event, and returns 202 with the job.
func (h *Handlers) RequestErasure(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	var req erasureReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if !req.ConfirmIrreversible {
		return web.Invalid(web.FieldError{
			Pointer: "/confirm_irreversible",
			Message: "Must be true to request account erasure.",
		})
	}
	if err := reauth.Check(r, reauth.Default); err != nil {
		return err
	}

	var jobID string
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := identity.ForUpdate(ctx, tx, caller.User.ID)
		if err != nil {
			return err
		}
		if cur.Status == "erasure_pending" {
			return web.Problem(web.InvalidTransition, "Account erasure is already pending.")
		}
		if _, err := tx.Exec(ctx, `
			UPDATE app_user
			   SET status = 'erasure_pending',
			       meta = meta || jsonb_build_object('erasure_from', status)
			 WHERE id = $1`, cur.ID); err != nil {
			return err
		}
		jobID, err = jobs.Insert(ctx, tx, jobs.New{
			Kind:      jobs.UserErasure,
			CreatedBy: cur.ID,
			Params:    map[string]any{"user_id": cur.ID},
		})
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:      cur.ID,
			Action:     "user.erasure_request",
			ObjectType: "user",
			ObjectID:   cur.ID,
			Detail:     map[string]any{"job_id": jobID},
		})
	})
	if err != nil {
		return err
	}
	job, err := jobs.Get(ctx, h.Pool, jobID)
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusAccepted, job)
}
