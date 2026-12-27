package revisions

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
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
type revision struct {
	RevNo        int                      `json:"rev_no"`
	At           ist.Time                 `json:"at"`
	By           catalogue.UserRef        `json:"by"`
	Note         *string                  `json:"note"`
	BundleSHA256 *string                  `json:"bundle_sha256,omitempty"`
	S3Prefix     *string                  `json:"s3_prefix,omitempty"`
	ItemIDs      []string                 `json:"item_ids"`
	Schedule     map[string]scheduleEntry `json:"schedule"`
	QuestionBank json.RawMessage          `json:"question_bank"`
	Manifest     json.RawMessage          `json:"manifest,omitempty"`
	SourceRepo   *string                  `json:"source_repo,omitempty"`
	SourceCommit *string                  `json:"source_commit,omitempty"`
}
type scheduleEntry struct {
	StartsAt *ist.Time `json:"starts_at"`
	EndsAt   *ist.Time `json:"ends_at"`
}

func (h *Handlers) visible(ctx context.Context, ref, userID string, permission string) (*catalogue.Run, error) {
	run, err := catalogue.VisibleRun(ctx, h.Pool, userID, ref, false)
	if err != nil {
		return nil, err
	}
	ok, err := authz.Allowed(ctx, h.Pool, userID, permission, run.Chain())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, web.Problem(web.Forbidden, permission+" is required.")
	}
	return run, nil
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	userID := auth.Caller(ctx).User.ID
	run, err := h.visible(ctx, r.PathValue("run"), userID, "run.write")
	if err != nil {
		if p, ok := err.(*web.Error); ok && p.Kind == web.Forbidden {
			run, err = h.visible(ctx, r.PathValue("run"), userID, "run.approve")
		}
	}
	if err != nil {
		return err
	}
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "run-revisions|"+run.ID+"|"+userID, max)
	if err != nil {
		return err
	}
	args := []any{run.ID, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		n, err := strconv.Atoi(pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, n)
		cond = " AND x<$3"
	}
	rows, err := h.Pool.Query(ctx, `SELECT revisions -> (x-1) FROM run,generate_series(1,jsonb_array_length(revisions)) AS x WHERE id=$1`+cond+` ORDER BY x DESC LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		delete(obj, "manifest")
		b, _ := json.Marshal(obj)
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(raw json.RawMessage) []string {
		var x struct {
			RevNo int `json:"rev_no"`
		}
		_ = json.Unmarshal(raw, &x)
		return []string{strconv.Itoa(x.RevNo)}
	}))
}

func (h *Handlers) One(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	run, err := h.visible(ctx, r.PathValue("run"), auth.Caller(ctx).User.ID, "run.write")
	if err != nil {
		if p, ok := err.(*web.Error); ok && p.Kind == web.Forbidden {
			run, err = h.visible(ctx, r.PathValue("run"), auth.Caller(ctx).User.ID, "run.approve")
		}
	}
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(r.PathValue("rev_no"))
	if err != nil || n < 1 || n > math.MaxInt32 {
		return web.Problem(web.NotFound, "No such revision.")
	}
	var value json.RawMessage
	err = h.Pool.QueryRow(ctx, `SELECT revisions -> ($2-1) FROM run WHERE id=$1 AND jsonb_array_length(revisions)>=$2`, run.ID, n).Scan(&value)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such revision.")
	}
	if err != nil {
		return err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(value, &obj); err != nil {
		return err
	}
	if r.URL.Query().Get("include") != "manifest" {
		delete(obj, "manifest")
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, obj)
}

func (h *Handlers) Schedule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	run, err := catalogue.VisibleRun(ctx, h.Pool, permissionCaller(ctx), r.PathValue("run"), false)
	if err != nil {
		return err
	}
	if run.CurrentRev == nil {
		return web.Problem(web.NotFound, "This run has no current revision.")
	}
	var raw json.RawMessage
	err = h.Pool.QueryRow(ctx, `SELECT revisions -> ($2-1) -> 'schedule' FROM run WHERE id=$1`, run.ID, *run.CurrentRev).Scan(&raw)
	if err != nil {
		return err
	}
	schedule := map[string]json.RawMessage{}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &schedule); err != nil {
			return err
		}
	}
	// Only the items the outline shows this caller, so the schedule does not
	// name hidden ones.
	rv, err := access.CurrentRevision(ctx, h.Pool, run)
	if err != nil {
		return err
	}
	c, err := access.CallerFor(ctx, h.Pool, permissionCaller(ctx), run)
	if err != nil {
		return err
	}
	now := time.Now()
	for id := range schedule {
		if rv == nil {
			delete(schedule, id)
			continue
		}
		it := rv.Find(id)
		if it == nil || !access.Decide(c, run, it, now).Found {
			delete(schedule, id)
		}
	}
	if schedule == nil {
		schedule = map[string]json.RawMessage{}
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, schedule)
}

type createRequest struct {
	Kind           string                   `json:"kind"`
	UploadID       string                   `json:"upload_id"`
	SourceCommit   string                   `json:"source_commit"`
	Note           *string                  `json:"note"`
	QuestionBankID *string                  `json:"question_bank_id"`
	Schedule       map[string]scheduleEntry `json:"schedule"`
}

func (h *Handlers) Create(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req createRequest
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	run, err := catalogue.VisibleRun(ctx, h.Pool, caller.ID, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	allowed, err := authz.Allowed(ctx, h.Pool, caller.ID, "revision.append", run.Chain())
	if err != nil {
		return err
	}
	if !allowed {
		return web.Problem(web.Forbidden, "revision.append is required.")
	}
	if req.Kind != "bundle" && req.Kind != "forge" && req.Kind != "schedule" {
		return web.InvalidField("/kind", "kind must be bundle, forge or schedule.")
	}
	if req.QuestionBankID != nil {
		var ok bool
		err = h.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM question_bank WHERE id=$1 AND course_id=$2)`, *req.QuestionBankID, run.CourseID).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return web.InvalidField("/question_bank_id", "The question bank version is not in this Course.")
		}
	}
	if req.Kind == "schedule" {
		return h.appendSchedule(w, r, run, caller.ID, req)
	}
	if req.Kind == "bundle" && !catalogue.IsUUID(req.UploadID) {
		return web.InvalidField("/upload_id", "upload_id must be a UUID.")
	}
	if req.Kind == "forge" && req.SourceCommit == "" {
		return web.InvalidField("/source_commit", "source_commit is required.")
	}
	var job *jobs.Job
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var uploadID any
		params := map[string]any{"kind": req.Kind, "note": req.Note, "question_bank_id": req.QuestionBankID, "source_commit": req.SourceCommit}
		if req.Kind == "bundle" {
			var runID *string
			var status string
			var expires time.Time
			err := tx.QueryRow(ctx, `SELECT run_id,status,expires_at FROM upload WHERE id=$1 FOR UPDATE`, req.UploadID).Scan(&runID, &status, &expires)
			if db.NotFound(err) {
				return web.Problem(web.UploadUnusable, "This upload cannot be used for this Run.")
			}
			if err != nil {
				return err
			}
			if runID == nil || *runID != run.ID {
				return web.Problem(web.UploadUnusable, "The upload belongs to another Run or a Course.")
			}
			if status == "aborted" || status == "expired" || !time.Now().Before(expires) {
				return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
			}
			if status != "complete" {
				return web.Problem(web.UploadIncomplete, "Complete the upload before building a revision.")
			}
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM job WHERE upload_id=$1)`, req.UploadID).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return web.Problem(web.UploadUnusable, "This upload has already been used.")
			}
			uploadID = req.UploadID
			params["upload_id"] = req.UploadID
		}
		raw, _ := json.Marshal(params)
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO job(kind,status,created_by,run_id,upload_id,params) VALUES ('revision.build','queued',$1,$2,$3,$4) RETURNING id`, caller.ID, run.ID, uploadID, raw).Scan(&id); err != nil {
			return err
		}
		job, err = jobs.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "revision.build", ObjectType: "run", ObjectID: run.ID, OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"job": id, "kind": req.Kind}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/jobs/"+job.ID)
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handlers) appendSchedule(w http.ResponseWriter, r *http.Request, run *catalogue.Run, userID string, req createRequest) error {
	if run.CurrentRev == nil {
		return web.Problem(web.InvalidTransition, "A schedule revision needs a current revision.")
	}
	if req.Schedule == nil {
		return web.InvalidField("/schedule", "schedule is required.")
	}
	ctx := r.Context()
	var result json.RawMessage
	var revNo int
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var raw []byte
		var current int
		if err := tx.QueryRow(ctx, `SELECT revisions,current_rev FROM run WHERE id=$1 FOR UPDATE`, run.ID).Scan(&raw, &current); err != nil {
			return err
		}
		var all []json.RawMessage
		if err := json.Unmarshal(raw, &all); err != nil {
			return err
		}
		if current < 1 || current > len(all) {
			return web.Problem(web.InvalidTransition, "The Run has no current revision.")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(all[current-1], &obj); err != nil {
			return err
		}
		var itemIDs []string
		if err := json.Unmarshal(obj["item_ids"], &itemIDs); err != nil {
			return err
		}
		for id, entry := range req.Schedule {
			found := false
			for _, itemID := range itemIDs {
				if itemID == id {
					found = true
					break
				}
			}
			if !found {
				return web.InvalidField("/schedule/"+id, "The item is not in the current revision.")
			}
			if entry.StartsAt != nil && entry.EndsAt != nil && !entry.EndsAt.After(entry.StartsAt.Time) {
				return web.InvalidField("/schedule/"+id+"/ends_at", "ends_at must be after starts_at.")
			}
		}
		// api.md: only the entries given are replaced; the rest are copied.
		merged := map[string]json.RawMessage{}
		if old := obj["schedule"]; len(old) > 0 {
			if err := json.Unmarshal(old, &merged); err != nil {
				return err
			}
		}
		if merged == nil {
			merged = map[string]json.RawMessage{}
		}
		for id, entry := range req.Schedule {
			merged[id], _ = json.Marshal(entry)
		}
		schedule, _ := json.Marshal(merged)
		obj["schedule"] = schedule
		// The new revision uses the same files. Say so where the copied one
		// left it to its rev_no, which is about to change.
		var prefix string
		if p := obj["s3_prefix"]; len(p) > 0 {
			if err := json.Unmarshal(p, &prefix); err != nil {
				return err
			}
		}
		if prefix == "" {
			obj["s3_prefix"], _ = json.Marshal(catalogue.RevisionPrefix(run.ID, current, ""))
		}
		revNo = len(all) + 1
		now, _ := json.Marshal(ist.Of(ist.Now()))
		by, _ := json.Marshal(catalogue.UserRef{ID: userID})
		obj["rev_no"], obj["at"], obj["by"] = json.RawMessage(strconv.Itoa(revNo)), now, by
		if req.Note != nil {
			obj["note"], _ = json.Marshal(req.Note)
		}
		entry, _ := json.Marshal(obj)
		all = append(all, entry)
		updated, _ := json.Marshal(all)
		if _, err := tx.Exec(ctx, `UPDATE run SET revisions=$2::jsonb,current_rev=$3 WHERE id=$1`, run.ID, updated, revNo); err != nil {
			return db.MapError(err)
		}
		result = entry
		return audit.Write(ctx, tx, audit.Event{Actor: userID, Action: "revision.append", ObjectType: "run", ObjectID: run.ID, OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"rev_no": revNo}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/runs/"+run.Short()+"/revisions/"+strconv.Itoa(revNo))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, json.RawMessage(result))
}

func permissionCaller(ctx context.Context) string {
	p := auth.Caller(ctx)
	if p == nil {
		return ""
	}
	return p.User.ID
}
