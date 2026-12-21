// Package jobs inserts and reads asynchronous work records (api.md section 3).
package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Job is the public Job representation.
type Job struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Status     string            `json:"status"`
	Run        *catalogue.RunRef `json:"run"`
	Course     *courseRef        `json:"course"`
	CreatedBy  *userRef          `json:"created_by"`
	CreatedAt  ist.Time          `json:"created_at"`
	StartedAt  *ist.Time         `json:"started_at"`
	FinishedAt *ist.Time         `json:"finished_at"`
	Result     json.RawMessage   `json:"result"`
	Problem    json.RawMessage   `json:"problem"`
	Warnings   json.RawMessage   `json:"warnings"`
}

type userRef struct {
	ID string `json:"id"`
}
type courseRef struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Code  string `json:"code"`
	Title string `json:"title"`
}

// Insert creates a queued Job. It deliberately does not dispatch a worker;
// workers are a separate service.
func Insert(ctx context.Context, tx db.Q, kind string, runID, courseID, createdBy string, params any) (*Job, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO job (kind, run_id, course_id, created_by, params)
		VALUES ($1, nullif($2, '')::uuid, nullif($3, '')::uuid, nullif($4, '')::uuid, $5::jsonb) RETURNING id`,
		kind, runID, courseID, createdBy, raw).Scan(&id)
	if err != nil {
		return nil, err
	}
	return byID(ctx, tx, id)
}

const selectJob = `SELECT j.id, j.kind, j.status, j.run_id, ru.code, c.code, ru.name,
	 j.course_id, c.slug, c.title, j.created_by, j.created_at, j.started_at, j.finished_at,
	 j.result, j.problem, j.warnings
	FROM job j LEFT JOIN run ru ON ru.id = j.run_id LEFT JOIN course c ON c.id = coalesce(j.course_id, ru.course_id)`

func byID(ctx context.Context, q db.Q, id string) (*Job, error) {
	var j Job
	var runID, runCode, courseID, slug, userID *string
	var courseCode, runName, courseTitle *string
	var created time.Time
	var started, finished *time.Time
	var result, problem, warnings []byte
	err := q.QueryRow(ctx, selectJob+` WHERE j.id = $1`, id).Scan(&j.ID, &j.Kind, &j.Status,
		&runID, &runCode, &courseCode, &runName, &courseID, &slug, &courseTitle, &userID,
		&created, &started, &finished, &result, &problem, &warnings)
	if err != nil {
		return nil, err
	}
	if runID != nil {
		j.Run = &catalogue.RunRef{ID: *runID, Short: *courseCode + "-" + *runCode, Name: *runName}
	}
	if courseID != nil {
		j.Course = &courseRef{ID: *courseID, Short: *slug, Code: *courseCode, Title: *courseTitle}
	}
	if userID != nil {
		j.CreatedBy = &userRef{ID: *userID}
	}
	j.CreatedAt = ist.Of(created)
	if started != nil {
		v := ist.Of(*started)
		j.StartedAt = &v
	}
	if finished != nil {
		v := ist.Of(*finished)
		j.FinishedAt = &v
	}
	if len(result) != 0 {
		j.Result = json.RawMessage(result)
	}
	if len(problem) != 0 {
		j.Problem = json.RawMessage(problem)
	}
	j.Warnings = json.RawMessage(warnings)
	return &j, nil
}

// Load reads one Job for an endpoint that inserted it in the same transaction.
func Load(ctx context.Context, q db.Q, id string) (*Job, error) { return byID(ctx, q, id) }

// Handlers serves GET /jobs/{id}.
type Handlers struct{ Pool *pgxpool.Pool }

func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such job.")
	}
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	j, err := byID(ctx, h.Pool, id)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such job.")
	}
	if err != nil {
		return err
	}
	// System Jobs with no Run and no creator are hidden from everyone.
	if j.CreatedBy == nil && j.Run == nil {
		return web.Problem(web.NotFound, "No such job.")
	}
	allowed := j.CreatedBy != nil && j.CreatedBy.ID == caller.ID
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
	if !allowed && j.Kind == "qb.build" && j.Course != nil {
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
