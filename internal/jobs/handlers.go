package jobs

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves GET /jobs/{id}. The Job type and Get are feature's;
// the visibility rules are sahil's (kept from the sahil/ekam side).
type Handlers struct{ Pool *pgxpool.Pool }

func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	caller := auth.Caller(ctx).User
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such job.")
	}
	j, err := Get(ctx, h.Pool, id)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such job.")
	}
	if err != nil {
		return err
	}
	if j.CreatedBy == nil && j.Run == nil {
		return web.Problem(web.NotFound, "No such job.")
	}
	allowed := j.CreatedBy != nil && j.CreatedBy.ID == caller.ID
	// A suspended or erasure_pending User may follow only their erasure Job.
	if caller.Status != identity.Active && !(allowed && j.Kind == UserErasure) {
		return web.Problem(web.UserSuspended, "The account is suspended.")
	}
	if !allowed && j.Run != nil {
		var courseID, orgID string
		if err := h.Pool.QueryRow(ctx, `SELECT course_id, org_id FROM run WHERE id=$1`, j.Run.ID).Scan(&courseID, &orgID); err != nil {
			return err
		}
		allowed, err = authz.Allowed(ctx, h.Pool, caller.ID, "run.write", authz.RunChain(j.Run.ID, courseID, orgID))
		if err != nil {
			return err
		}
	}
	if !allowed && j.Kind == QBBuild && j.Course != nil {
		var orgID string
		if err := h.Pool.QueryRow(ctx, `SELECT org_id FROM course WHERE id=$1`, j.Course.ID).Scan(&orgID); err != nil {
			return err
		}
		allowed, err = authz.QuestionBankWrite(ctx, h.Pool, caller.ID, j.Course.ID, orgID)
		if err != nil {
			return err
		}
	}
	if !allowed {
		return web.Problem(web.NotFound, "No such job.")
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, j)
}
