package questionbank

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct {
	Pool  *pgxpool.Pool
	Pager *web.Pager
}
type Version struct {
	ID          string              `json:"id"`
	Course      catalogue.CourseRef `json:"course"`
	VersionNo   int                 `json:"version_no"`
	Note        *string             `json:"note"`
	SHA256      string              `json:"sha256"`
	QuestionIDs []Question          `json:"question_ids,omitempty"`
	CreatedBy   catalogue.UserRef   `json:"created_by"`
	CreatedAt   ist.Time            `json:"created_at"`
	created     time.Time
}
type Question struct {
	ID   string   `json:"id"`
	Tags []string `json:"tags"`
}
type Bank struct {
	Course catalogue.CourseRef `json:"course"`
	Latest *Version            `json:"latest"`
}

// refuse is the answer to a caller without the permission: 404 when they may
// not see the Course at all, so that it does not show that the Course exists.
func (h *Handlers) refuse(ctx context.Context, userID, courseID, orgID, detail string) error {
	read, err := authz.QuestionBankRead(ctx, h.Pool, userID, courseID, orgID)
	if err != nil {
		return err
	}
	if !read {
		visible, err := catalogue.CourseVisible(ctx, h.Pool, userID, &catalogue.Course{ID: courseID, OrgID: orgID})
		if err != nil {
			return err
		}
		if !visible {
			return web.Problem(web.NotFound, "No such course.")
		}
	}
	return web.Problem(web.Forbidden, detail)
}

func (h *Handlers) course(ctx context.Context, ref string, userID string, write bool) (catalogue.CourseRef, string, error) {
	var c catalogue.CourseRef
	var orgID string
	err := h.Pool.QueryRow(ctx, `SELECT id,slug,code,title,org_id FROM course WHERE id::text=$1 OR slug=$1`, ref).Scan(&c.ID, &c.Short, &c.Code, &c.Title, &orgID)
	if db.NotFound(err) {
		return c, "", web.Problem(web.NotFound, "No such course.")
	}
	if err != nil {
		return c, "", err
	}
	if write {
		ok, err := authz.QuestionBankWrite(ctx, h.Pool, userID, c.ID, orgID)
		if err != nil {
			return c, "", err
		}
		if !ok {
			return c, "", h.refuse(ctx, userID, c.ID, orgID, "qb.write is required.")
		}
	} else {
		ok, err := authz.QuestionBankRead(ctx, h.Pool, userID, c.ID, orgID)
		if err != nil {
			return c, "", err
		}
		if !ok {
			return c, "", h.refuse(ctx, userID, c.ID, orgID, "qb.write or run.write is required.")
		}
	}
	return c, orgID, nil
}

func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, _, err := h.course(ctx, r.PathValue("course"), auth.Caller(ctx).User.ID, false)
	if err != nil {
		return err
	}
	v, err := h.version(ctx, c, 0, true)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No question bank version exists yet.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, Bank{Course: c, Latest: v})
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, _, err := h.course(ctx, r.PathValue("course"), auth.Caller(ctx).User.ID, false)
	if err != nil {
		return err
	}
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "question-bank-versions|"+c.ID+"|"+auth.Caller(ctx).User.ID, max)
	if err != nil {
		return err
	}
	args := []any{c.ID, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		n, err := strconv.Atoi(pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, n)
		cond = " AND version_no < $3"
	}
	rows, err := h.Pool.Query(ctx, `SELECT id,version_no,note,sha256,created_by,created_at FROM question_bank WHERE course_id=$1`+cond+` ORDER BY version_no DESC LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*Version{}
	for rows.Next() {
		v := &Version{Course: c}
		if err := rows.Scan(&v.ID, &v.VersionNo, &v.Note, &v.SHA256, &v.CreatedBy.ID, &v.created); err != nil {
			return err
		}
		v.CreatedAt = ist.Of(v.created)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	// The list carries hashes, question ids and tags, never the questions.
	for _, v := range out {
		items, err := h.items(ctx, v.ID)
		if err != nil {
			return err
		}
		v.QuestionIDs = items
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(v *Version) []string { return []string{strconv.Itoa(v.VersionNo)} }))
}

func (h *Handlers) One(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, _, err := h.course(ctx, r.PathValue("course"), auth.Caller(ctx).User.ID, false)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(r.PathValue("version_no"))
	if err != nil || n < 1 || n > math.MaxInt32 {
		return web.Problem(web.NotFound, "No such question bank version.")
	}
	v, err := h.version(ctx, c, n, true)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such question bank version.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, v)
}

func (h *Handlers) version(ctx context.Context, c catalogue.CourseRef, n int, withItems bool) (*Version, error) {
	var v Version
	v.Course = c
	args := []any{c.ID}
	cond := ""
	if n > 0 {
		args = append(args, n)
		cond = " AND version_no=$2"
	}
	err := h.Pool.QueryRow(ctx, `SELECT id,version_no,note,sha256,created_by,created_at FROM question_bank WHERE course_id=$1`+cond+` ORDER BY version_no DESC LIMIT 1`, args...).Scan(&v.ID, &v.VersionNo, &v.Note, &v.SHA256, &v.CreatedBy.ID, &v.created)
	if err != nil {
		return nil, err
	}
	v.CreatedAt = ist.Of(v.created)
	if withItems {
		items, err := h.items(ctx, v.ID)
		if err != nil {
			return nil, err
		}
		v.QuestionIDs = items
	}
	return &v, nil
}

func (h *Handlers) items(ctx context.Context, bankID string) ([]Question, error) {
	rows, err := h.Pool.Query(ctx, `SELECT question_id,tags FROM question_bank_item WHERE question_bank_id=$1 ORDER BY question_id`, bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Question{}
	for rows.Next() {
		var q Question
		var tags []byte
		if err := rows.Scan(&q.ID, &tags); err != nil {
			return nil, err
		}
		if len(tags) > 0 {
			if err := json.Unmarshal(tags, &q.Tags); err != nil {
				return nil, err
			}
		}
		if q.Tags == nil {
			q.Tags = []string{}
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (h *Handlers) Build(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	c, orgID, err := h.course(ctx, r.PathValue("course"), caller.ID, true)
	if err != nil {
		return err
	}
	var req struct {
		UploadID string  `json:"upload_id"`
		Note     *string `json:"note"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if !catalogue.IsUUID(req.UploadID) {
		return web.InvalidField("/upload_id", "upload_id must be a UUID.")
	}
	var job *jobs.Job
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var courseID *string
		var status string
		var expires time.Time
		err := tx.QueryRow(ctx, `SELECT course_id,status,expires_at FROM upload WHERE id=$1 FOR UPDATE`, req.UploadID).Scan(&courseID, &status, &expires)
		if db.NotFound(err) {
			return web.Problem(web.UploadUnusable, "This upload cannot be used for a question bank.")
		}
		if err != nil {
			return err
		}
		if courseID == nil || *courseID != c.ID {
			return web.Problem(web.UploadUnusable, "The upload belongs to another Course or a Run.")
		}
		if status == "expired" || status == "aborted" || !time.Now().Before(expires) {
			return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
		}
		if status != "complete" {
			return web.Problem(web.UploadIncomplete, "Complete the upload before building a question bank.")
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM job WHERE upload_id=$1)`, req.UploadID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return web.Problem(web.UploadUnusable, "This upload has already been used.")
		}
		params := map[string]any{"upload_id": req.UploadID, "note": req.Note}
		raw, _ := json.Marshal(params)
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO job(kind,status,created_by,course_id,upload_id,params) VALUES ('qb.build','queued',$1,$2,$3,$4) RETURNING id`, caller.ID, c.ID, req.UploadID, raw).Scan(&id); err != nil {
			return err
		}
		job, err = jobs.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "qb.build", ObjectType: "course", ObjectID: c.ID, OrgID: orgID, Detail: map[string]any{"job": id, "upload_id": req.UploadID}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/jobs/"+job.ID)
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusAccepted, job)
}
