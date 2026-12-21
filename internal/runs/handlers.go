package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
	Pool          *pgxpool.Pool
	Pager         *web.Pager
	PublicBaseURL string
}
type jobged struct {
	catalogue.RunJSON
	Job *jobLink `json:"job,omitempty"`
}
type jobLink struct {
	ID   string `json:"id"`
	Href string `json:"href"`
}

func (h *Handlers) render(ctx context.Context, userID string, ref string) (catalogue.RunJSON, *catalogue.Run, error) {
	run, err := catalogue.VisibleRun(ctx, h.Pool, userID, ref, false)
	if err != nil {
		return catalogue.RunJSON{}, nil, err
	}
	view, err := catalogue.ViewFor(ctx, h.Pool, userID, run)
	if err != nil {
		return catalogue.RunJSON{}, nil, err
	}
	rd := catalogue.Renderer{PublicBaseURL: h.PublicBaseURL}
	obj := rd.RenderRun(run, view)
	return obj, run, nil
}

func (h *Handlers) Create(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req struct {
		Name             string          `json:"name"`
		StartsAt         *ist.Time       `json:"starts_at"`
		EndsAt           *ist.Time       `json:"ends_at"`
		EnrolOpensAt     *ist.Time       `json:"enrol_opens_at"`
		EnrolClosesAt    *ist.Time       `json:"enrol_closes_at"`
		Capacity         *int            `json:"capacity"`
		AccessMode       string          `json:"access_mode"`
		AccessAudience   *string         `json:"access_audience"`
		CertificateRules json.RawMessage `json:"certificate_rules"`
		Meta             map[string]any  `json:"meta"`
		ForkOf           *string         `json:"fork_of"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.Name == "" {
		return web.InvalidField("/name", "name is required.")
	}
	if req.AccessMode == "" {
		req.AccessMode = "closed"
	}
	if req.AccessMode != "closed" && req.AccessMode != "open" && req.AccessMode != "preview" {
		return web.InvalidField("/access_mode", "access_mode must be closed, open or preview.")
	}
	if req.AccessMode == "closed" && req.AccessAudience != nil || req.AccessMode != "closed" && req.AccessAudience == nil {
		return web.InvalidField("/access_audience", "access_audience must be null for closed mode and set otherwise.")
	}
	var courseID, orgID string
	var courseCode string
	err := h.Pool.QueryRow(ctx, `SELECT id,org_id,code FROM course WHERE id::text=$1 OR slug=$1`, r.PathValue("course")).Scan(&courseID, &orgID, &courseCode)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such course.")
	}
	if err != nil {
		return err
	}
	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "run.create", authz.CourseChain(courseID, orgID))
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "run.create is required.")
	}
	var sourceRun *catalogue.Run
	if req.ForkOf != nil {
		sourceRun, err = catalogue.VisibleRun(ctx, h.Pool, caller.ID, *req.ForkOf, false)
		if err != nil {
			return err
		}
		yes, err := authz.Allowed(ctx, h.Pool, caller.ID, "repo.read", sourceRun.Chain())
		if err != nil {
			return err
		}
		if !yes {
			return web.Problem(web.Forbidden, "repo.read is required on the source Run.")
		}
	}
	var runID, code string
	var job *jobs.Job
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM course WHERE id=$1 FOR UPDATE`, courseID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT lpad(to_hex(n),3,'0') FROM generate_series(0,4095) n WHERE NOT EXISTS(SELECT 1 FROM run WHERE course_id=$1 AND code=lpad(to_hex(n),3,'0')) ORDER BY n LIMIT 1`, courseID).Scan(&code)
		if err != nil {
			return err
		}
		rawRules := req.CertificateRules
		if len(rawRules) == 0 {
			rawRules = json.RawMessage(`null`)
		}
		meta := req.Meta
		if meta == nil {
			meta = map[string]any{}
		}
		m, _ := json.Marshal(meta)
		if err := tx.QueryRow(ctx, `INSERT INTO run(course_id,org_id,code,name,status,starts_at,ends_at,enrol_opens_at,enrol_closes_at,capacity,access_mode,access_audience,certificate_rules,meta,revisions,current_rev) VALUES($1,$2,$3,$4,'draft',$5,$6,$7,$8,$9,$10,$11,$12,$13,'[]',NULL) RETURNING id`, courseID, orgID, code, req.Name, timePtr(req.StartsAt), timePtr(req.EndsAt), timePtr(req.EnrolOpensAt), timePtr(req.EnrolClosesAt), req.Capacity, req.AccessMode, req.AccessAudience, rawRules, m).Scan(&runID); err != nil {
			return err
		}
		for _, grant := range []struct{ role, scope, scopeID string }{{"author", "run", runID}, {"course_moderator", "course", courseID}} {
			var grantID string
			if err := tx.QueryRow(ctx, `INSERT INTO role_grant(user_id,role_id,scope_type,scope_id,granted_by) SELECT $1,id,$2,$3,$1 FROM role WHERE name=$4 RETURNING id`, caller.ID, grant.scope, grant.scopeID, grant.role).Scan(&grantID); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "role.grant", ObjectType: "role_grant", ObjectID: grantID, OrgID: orgID, RunID: runID, Detail: map[string]any{"role": grant.role, "scope_type": grant.scope, "user": caller.ID}}); err != nil {
				return err
			}
		}
		job, err = jobs.Insert(ctx, tx, "repo.create", runID, "", caller.ID, map[string]any{"fork_of": req.ForkOf})
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "run.create", ObjectType: "run", ObjectID: runID, OrgID: orgID, RunID: runID, Detail: map[string]any{"fork_of": req.ForkOf}})
	})
	if err != nil {
		return err
	}
	obj, _, err := h.render(ctx, caller.ID, runID)
	if err != nil {
		return err
	}
	out := jobged{RunJSON: obj, Job: &jobLink{ID: job.ID, Href: "/api/v1/jobs/" + job.ID}}
	w.Header().Set("Location", "/api/v1/runs/"+courseCode+"-"+code)
	w.Header().Set("ETag", web.ETag(obj.ID, obj.UpdatedAt.Time))
	return web.WriteJSON(w, http.StatusCreated, out)
}

func timePtr(t *ist.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	x := t.Time
	return &x
}

func (h *Handlers) ActionAs(action string) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error { return h.action(w, r, action) }
}
func (h *Handlers) action(w http.ResponseWriter, r *http.Request, action string) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	run, err := catalogue.VisibleRun(ctx, h.Pool, caller.ID, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	permission := map[string]string{"submit": "run.submit", "approve": "run.approve", "reject": "run.reject", "archive": "run.write", "suspend": "run.takedown", "restore": "run.restore"}[action]
	if permission == "" {
		return web.Problem(web.NotFound, "No such action.")
	}
	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, permission, run.Chain())
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, permission+" is required.")
	}
	var reason string
	if action == "reject" || action == "suspend" || action == "restore" {
		var body struct {
			Reason string `json:"reason"`
		}
		if _, err := web.ReadBody(r, &body, false, web.MediaJSON); err != nil {
			return err
		}
		reason = body.Reason
		if reason == "" {
			return web.InvalidField("/reason", "reason is required.")
		}
	} else if _, err := web.ReadBody(r, &struct{}{}, true, web.MediaJSON); err != nil {
		return err
	}
	var job *jobs.Job
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := catalogue.FindRun(ctx, tx, run.ID, true)
		if err != nil {
			return err
		}
		status := cur.Status
		meta := cur.Meta
		detail := map[string]any{}
		jobKind := ""
		switch action {
		case "submit":
			if status != "draft" {
				return web.Problem(web.InvalidTransition, "Only a draft Run can be submitted.")
			}
			status = "submitted"
		case "approve":
			if status != "draft" && status != "submitted" {
				return web.Problem(web.InvalidTransition, "Only a draft or submitted Run can be approved.")
			}
			missing := []string{}
			if cur.CurrentRev == nil || *cur.CurrentRev < 1 {
				missing = append(missing, "current_rev")
			}
			if cur.StartsAt == nil {
				missing = append(missing, "starts_at")
			}
			if cur.EnrolOpensAt == nil {
				missing = append(missing, "enrol_opens_at")
			}
			if cur.EnrolClosesAt == nil {
				missing = append(missing, "enrol_closes_at")
			}
			if len(missing) > 0 {
				return web.Problem(web.InvalidTransition, "The Run is missing approval requirements.").With("missing", missing)
			}
			status = statusFor(cur, ist.Now())
		case "reject":
			if status != "submitted" {
				return web.Problem(web.InvalidTransition, "Only a submitted Run can be rejected.")
			}
			status = "draft"
			detail["reason"] = reason
			jobKind = "notice.fanout"
		case "archive":
			if status != "closed" {
				return web.Problem(web.InvalidTransition, "Only a closed Run can be archived.")
			}
			status = "archived"
		case "suspend":
			if status == "draft" || status == "suspended" {
				return web.Problem(web.InvalidTransition, "This Run cannot be suspended from its current state.")
			}
			meta["suspended_from"] = status
			status = "suspended"
			detail["reason"] = reason
			jobKind = "run.purge"
		case "restore":
			if status != "suspended" {
				return web.Problem(web.InvalidTransition, "Only a suspended Run can be restored.")
			}
			from, _ := meta["suspended_from"].(string)
			status = from
			if from == "scheduled" || from == "enrolling" || from == "running" {
				status = statusFor(cur, ist.Now())
			}
			delete(meta, "suspended_from")
			detail["reason"] = reason
			jobKind = "run.rebuild_public"
		}
		mb, _ := json.Marshal(meta)
		if _, err := tx.Exec(ctx, `UPDATE run SET status=$2,meta=$3::jsonb WHERE id=$1`, run.ID, status, mb); err != nil {
			return err
		}
		if jobKind != "" {
			params := map[string]any{"reason": reason}
			if action == "reject" {
				params["kind"] = "forum"
				params["audience"] = "authors"
				params["text"] = reason
			}
			job, err = jobs.Insert(ctx, tx, jobKind, run.ID, "", caller.ID, params)
			if err != nil {
				return err
			}
		}
		event := map[string]string{"submit": "run.submit", "approve": "run.approve", "reject": "run.reject", "archive": "run.archive", "suspend": "run.suspend", "restore": "run.restore"}[action]
		detail["from"], detail["to"] = cur.Status, status
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: event, ObjectType: "run", ObjectID: run.ID, OrgID: run.OrgID, RunID: run.ID, Detail: detail})
	})
	if err != nil {
		return err
	}
	obj, _, err := h.render(ctx, caller.ID, run.ID)
	if err != nil {
		return err
	}
	out := jobged{RunJSON: obj}
	if job != nil {
		out.Job = &jobLink{ID: job.ID, Href: "/api/v1/jobs/" + job.ID}
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, out)
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	bind := "my-runs|" + caller.ID + "|" + r.URL.Query().Get("status") + "|" + r.URL.Query().Get("org") + "|" + r.URL.Query().Get("course")
	pg, err := h.Pager.Parse(r, bind, max)
	if err != nil {
		return err
	}
	args := []any{caller.ID, pg.Limit + 1}
	where := ` WHERE (access_check($1,'run.write',ARRAY['run','course','org','platform'],ARRAY[ru.id,c.id,o.id,NULL]::uuid[]) OR access_check($1,'run.approve',ARRAY['run','course','org','platform'],ARRAY[ru.id,c.id,o.id,NULL]::uuid[]) OR access_check($1,'run.takedown',ARRAY['run','course','org','platform'],ARRAY[ru.id,c.id,o.id,NULL]::uuid[]))`
	if v := r.URL.Query().Get("status"); v != "" {
		args = append(args, v)
		where += fmt.Sprintf(" AND ru.status=$%d", len(args))
	}
	if v := r.URL.Query().Get("org"); v != "" {
		args = append(args, v)
		where += fmt.Sprintf(" AND o.id::text=$%d", len(args))
	}
	if v := r.URL.Query().Get("course"); v != "" {
		args = append(args, v)
		where += fmt.Sprintf(" AND (c.id::text=$%d OR c.slug=$%d)", len(args), len(args))
	}
	if pg.After != nil {
		args = append(args, pg.After[0], pg.After[1])
		where += fmt.Sprintf(" AND (ru.created_at,ru.id::text)<($%d,$%d)", len(args)-1, len(args))
	}
	query := `SELECT ru.id FROM run ru JOIN course c ON c.id=ru.course_id JOIN org o ON o.id=ru.org_id` + where + fmt.Sprintf(" ORDER BY ru.created_at DESC,ru.id::text DESC LIMIT $%d", len(args))
	rows, err := h.Pool.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []catalogue.RunJSON{}
	keys := [][]string{}
	for _, id := range ids {
		obj, run, err := h.render(ctx, caller.ID, id)
		if err != nil {
			return err
		}
		out = append(out, obj)
		keys = append(keys, []string{run.CreatedAt.Format(time.RFC3339Nano), run.ID})
	}
	w.Header().Set("Cache-Control", "no-store")
	list := web.Finish(h.Pager, pg, out, func(obj catalogue.RunJSON) []string {
		return []string{obj.CreatedAt.Time.Format(time.RFC3339Nano), obj.ID}
	})
	_ = keys
	return web.WriteJSON(w, http.StatusOK, list)
}

func (h *Handlers) Patch(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var patch map[string]json.RawMessage
	if _, err := web.ReadBody(r, &patch, false, web.MediaMergePatch); err != nil {
		return err
	}
	allowedFields := map[string]bool{"name": true, "starts_at": true, "ends_at": true, "enrol_opens_at": true, "enrol_closes_at": true, "capacity": true, "certificate_rules": true, "meta": true, "access_mode": true, "access_audience": true}
	for k := range patch {
		if !allowedFields[k] {
			return web.InvalidField("/"+k, "This field cannot be changed here.")
		}
	}
	run, err := catalogue.VisibleRun(ctx, h.Pool, caller.ID, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "run.write", run.Chain())
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "run.write is required.")
	}
	if err := web.CheckIfMatch(r, web.ETag(run.ID, run.UpdatedAt)); err != nil {
		return err
	}
	name := run.Name
	starts, ends, opens, closes := run.StartsAt, run.EndsAt, run.EnrolOpensAt, run.EnrolClosesAt
	capacity := run.Capacity
	mode, audience := run.AccessMode, run.AccessAudience
	rules := run.CertificateRules
	meta := make(map[string]any, len(run.Meta))
	for k, v := range run.Meta {
		meta[k] = v
	}
	dateChanges := map[string]any{}
	accessChanged := false
	parseTime := func(k string, current **time.Time) error {
		raw, ok := patch[k]
		if !ok {
			return nil
		}
		old := *current
		if string(raw) == "null" {
			*current = nil
		} else {
			var t ist.Time
			if err := json.Unmarshal(raw, &t); err != nil {
				return web.InvalidField("/"+k, "Send an ISO 8601 time with an explicit offset, or null.")
			}
			x := t.Time
			*current = &x
		}
		if (old == nil) != (*current == nil) || old != nil && *current != nil && !old.Equal(**current) {
			var ov, nv any
			if old != nil {
				ov = ist.Format(*old)
			}
			if *current != nil {
				nv = ist.Format(**current)
			}
			dateChanges[k] = map[string]any{"old": ov, "new": nv}
		}
		return nil
	}
	for _, x := range []struct {
		k string
		p **time.Time
	}{{"starts_at", &starts}, {"ends_at", &ends}, {"enrol_opens_at", &opens}, {"enrol_closes_at", &closes}} {
		if err := parseTime(x.k, x.p); err != nil {
			return err
		}
	}
	if raw, ok := patch["name"]; ok {
		if err := json.Unmarshal(raw, &name); err != nil || name == "" {
			return web.InvalidField("/name", "name must be a non-empty string.")
		}
	}
	if raw, ok := patch["capacity"]; ok {
		if string(raw) == "null" {
			capacity = nil
		} else {
			var v int
			if err := json.Unmarshal(raw, &v); err != nil || v < 1 {
				return web.InvalidField("/capacity", "capacity must be a positive integer or null.")
			}
			capacity = &v
		}
	}
	if raw, ok := patch["access_mode"]; ok {
		if err := json.Unmarshal(raw, &mode); err != nil || mode != "closed" && mode != "open" && mode != "preview" {
			return web.InvalidField("/access_mode", "access_mode must be closed, open or preview.")
		}
	}
	if raw, ok := patch["access_audience"]; ok {
		if string(raw) == "null" {
			audience = nil
		} else {
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				return web.InvalidField("/access_audience", "access_audience must be a string or null.")
			}
			audience = &v
		}
	}
	if mode == "closed" && audience != nil || mode != "closed" && audience == nil {
		return web.InvalidField("/access_audience", "access_audience must be null for closed mode and set otherwise.")
	}
	accessChanged = mode != run.AccessMode || !equalPtr(audience, run.AccessAudience)
	if raw, ok := patch["certificate_rules"]; ok {
		rules = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := patch["meta"]; ok {
		var changes map[string]json.RawMessage
		if err := json.Unmarshal(raw, &changes); err != nil || changes == nil {
			return web.InvalidField("/meta", "meta must be an object.")
		}
		if _, ok := changes["date_history"]; ok {
			return web.InvalidField("/meta/date_history", "date_history is managed by the server.")
		}
		for k, value := range changes {
			if string(value) == "null" {
				delete(meta, k)
				continue
			}
			var decoded any
			if err := json.Unmarshal(value, &decoded); err != nil {
				return web.InvalidField("/meta/"+k, "meta value must be valid JSON.")
			}
			meta[k] = decoded
		}
	}
	if len(dateChanges) > 0 {
		hist, _ := run.Meta["date_history"].([]any)
		entry := map[string]any{"at": ist.Format(ist.Now()), "by": map[string]string{"id": caller.ID}, "changes": dateChanges}
		hist = append(hist, entry)
		meta["date_history"] = hist
	}
	updated := *run
	updated.Name = name
	updated.StartsAt = starts
	updated.EndsAt = ends
	updated.EnrolOpensAt = opens
	updated.EnrolClosesAt = closes
	newStatus := run.Status
	if run.Status == "scheduled" || run.Status == "enrolling" || run.Status == "running" || run.Status == "closed" {
		if len(dateChanges) > 0 {
			newStatus = statusFor(&updated, ist.Now())
		}
	}
	var job *jobs.Job
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE run SET name=$2,starts_at=$3,ends_at=$4,enrol_opens_at=$5,enrol_closes_at=$6,capacity=$7,access_mode=$8,access_audience=$9,certificate_rules=$10,meta=$11::jsonb,status=$12 WHERE id=$1`, run.ID, name, starts, ends, opens, closes, capacity, mode, audience, rules, mustJSON(meta), newStatus); err != nil {
			return err
		}
		if accessChanged {
			var err error
			job, err = jobs.Insert(ctx, tx, "run.rebuild_public", run.ID, "", caller.ID, map[string]any{"access_mode": mode, "access_audience": audience})
			if err != nil {
				return err
			}
		}
		if newStatus != run.Status {
			if _, err := jobs.Insert(ctx, tx, "run.status_move", run.ID, "", caller.ID, map[string]any{"from": run.Status, "to": newStatus}); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "run.update", ObjectType: "run", ObjectID: run.ID, OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"name": name, "date_changes": dateChanges, "access_changed": accessChanged}}); err != nil {
			return err
		}
		if newStatus != run.Status {
			return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "run.move", ObjectType: "run", ObjectID: run.ID, OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"from": run.Status, "to": newStatus, "date_changes": dateChanges}})
		}
		return nil
	})
	if err != nil {
		return err
	}
	obj, _, err := h.render(ctx, caller.ID, run.ID)
	if err != nil {
		return err
	}
	out := jobged{RunJSON: obj}
	if job != nil {
		out.Job = &jobLink{ID: job.ID, Href: "/api/v1/jobs/" + job.ID}
	}
	w.Header().Set("ETag", web.ETag(obj.ID, obj.UpdatedAt.Time))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, out)
}
func equalPtr(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
func mustJSON(v any) []byte      { b, _ := json.Marshal(v); return b }
