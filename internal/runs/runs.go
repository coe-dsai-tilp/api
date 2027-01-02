// Package runs serves the Run lifecycle (commons docs/api.md section 5.4,
// flow 5): create, list, PATCH, and the state actions submit, approve,
// reject, archive, suspend and restore. Reading one Run is in catalogue.
package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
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

// Handlers serves the Run lifecycle.
type Handlers struct {
	Pool          *pgxpool.Pool
	Pager         *web.Pager
	Log           *slog.Logger
	PublicBaseURL string
	Forum         *ForumNoteClient
}

// Statuses a Run can have.
var allStatuses = []string{"draft", "submitted", "scheduled", "enrolling", "running", "closed", "archived", "suspended"}

// Meta keys the server writes. Clients may not set them.
var serverMetaKeys = []string{"date_history", "suspended_from"}

const maxNameLen = 200
const maxReasonLen = 2000

// runResponse is the Run, with a job member when the call started a Job
// (api.md section 1, Status codes).
type runResponse struct {
	catalogue.RunJSON
	Job *jobs.Ref `json:"job,omitempty"`
}

func callerID(r *http.Request) string {
	if c := auth.Caller(r.Context()); c != nil {
		return c.User.ID
	}
	return ""
}

// respond reads the Run again and writes it for the caller.
func (h *Handlers) respond(w http.ResponseWriter, r *http.Request, status int, runID, jobID string) error {
	ctx := r.Context()
	ru, err := catalogue.FindRun(ctx, h.Pool, runID, false)
	if err != nil {
		return err
	}
	v, err := catalogue.ViewFor(ctx, h.Pool, callerID(r), ru)
	if err != nil {
		return err
	}
	rd, err := catalogue.LoadRenderer(ctx, h.Pool, h.PublicBaseURL)
	if err != nil {
		return err
	}
	out := runResponse{RunJSON: rd.RenderRun(ru, v)}
	if jobID != "" {
		out.Job = jobs.RefOf(jobID)
	}
	w.Header().Set("ETag", web.ETag(ru.ID, ru.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	if status == http.StatusCreated {
		w.Header().Set("Location", "/api/v1/runs/"+ru.Short())
	}
	return web.WriteJSON(w, status, out)
}

// ---- Validation shared by create and PATCH ----

// fields is the writable state of a Run.
type fields struct {
	Name             string
	StartsAt         *time.Time
	EndsAt           *time.Time
	EnrolOpensAt     *time.Time
	EnrolClosesAt    *time.Time
	Capacity         *int
	AccessMode       string
	AccessAudience   *string
	CertificateRules json.RawMessage // nil means SQL null
	Meta             map[string]any
}

func fieldsOf(r *catalogue.Run) fields {
	meta := map[string]any{}
	for k, v := range r.Meta {
		meta[k] = v
	}
	var rules json.RawMessage
	if len(r.CertificateRules) > 0 && string(r.CertificateRules) != "null" {
		rules = r.CertificateRules
	}
	return fields{
		Name: r.Name, StartsAt: r.StartsAt, EndsAt: r.EndsAt, EnrolOpensAt: r.EnrolOpensAt,
		EnrolClosesAt: r.EnrolClosesAt, Capacity: r.Capacity, AccessMode: r.AccessMode,
		AccessAudience: r.AccessAudience, CertificateRules: rules, Meta: meta,
	}
}

func (f fields) dates() Dates {
	return Dates{StartsAt: f.StartsAt, EndsAt: f.EndsAt, EnrolOpensAt: f.EnrolOpensAt, EnrolClosesAt: f.EnrolClosesAt}
}

// check validates the whole state. requireDates is set for Runs past
// approval, whose status follows the dates.
func (f fields) check(requireDates bool) []web.FieldError {
	var errs []web.FieldError
	add := func(p, m string) { errs = append(errs, web.FieldError{Pointer: p, Message: m}) }
	if strings.TrimSpace(f.Name) == "" || len(f.Name) > maxNameLen {
		add("/name", "A name of 1 to 200 characters.")
	}
	switch f.AccessMode {
	case "open", "preview", "closed":
	default:
		add("/access_mode", "One of open, preview, closed.")
	}
	if f.AccessAudience != nil && *f.AccessAudience != "all" && *f.AccessAudience != "run_auditor" {
		add("/access_audience", "One of all, run_auditor, or null.")
	}
	if f.AccessMode == "closed" && f.AccessAudience != nil {
		add("/access_audience", "Must be null when access_mode is closed.")
	}
	if (f.AccessMode == "open" || f.AccessMode == "preview") && f.AccessAudience == nil {
		add("/access_audience", "Set it (all or run_auditor) when access_mode is open or preview.")
	}
	if f.Capacity != nil && (*f.Capacity < 1 || *f.Capacity > math.MaxInt32) {
		add("/capacity", fmt.Sprintf("A whole number from 1 to %d, or null.", math.MaxInt32))
	}
	if f.StartsAt != nil && f.EndsAt != nil && !f.EndsAt.After(*f.StartsAt) {
		add("/ends_at", "Must be after starts_at.")
	}
	if f.EnrolOpensAt != nil && f.EnrolClosesAt != nil && !f.EnrolClosesAt.After(*f.EnrolOpensAt) {
		add("/enrol_closes_at", "Must be after enrol_opens_at.")
	}
	if requireDates {
		if f.StartsAt == nil {
			add("/starts_at", "Cannot be null once the Run is approved.")
		}
		if f.EnrolOpensAt == nil {
			add("/enrol_opens_at", "Cannot be null once the Run is approved.")
		}
		if f.EnrolClosesAt == nil {
			add("/enrol_closes_at", "Cannot be null once the Run is approved.")
		}
	}
	if f.CertificateRules != nil {
		// The JSON schema of certificate_rules is not written yet. Until it
		// is, an object is accepted _(assumed)_.
		var m map[string]any
		if json.Unmarshal(f.CertificateRules, &m) != nil {
			add("/certificate_rules", "An object, or null.")
		}
	}
	return errs
}

func checkClientMeta(meta map[string]any) []web.FieldError {
	var errs []web.FieldError
	for _, k := range serverMetaKeys {
		if _, ok := meta[k]; ok {
			errs = append(errs, web.FieldError{Pointer: "/meta/" + k, Message: "Written by the server. It cannot be set."})
		}
	}
	return errs
}

func nullJSON(b json.RawMessage) any {
	if b == nil {
		return nil
	}
	return []byte(b)
}

// ---- POST /courses/{course}/runs ----

type createBody struct {
	Name             *string         `json:"name"`
	StartsAt         *ist.Time       `json:"starts_at"`
	EndsAt           *ist.Time       `json:"ends_at"`
	EnrolOpensAt     *ist.Time       `json:"enrol_opens_at"`
	EnrolClosesAt    *ist.Time       `json:"enrol_closes_at"`
	Capacity         *int            `json:"capacity"`
	AccessMode       *string         `json:"access_mode"`
	AccessAudience   *string         `json:"access_audience"`
	CertificateRules json.RawMessage `json:"certificate_rules"`
	Meta             map[string]any  `json:"meta"`
	ForkOf           *string         `json:"fork_of"`
}

func timePtr(t *ist.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.Time
	return &v
}

// Create is POST /courses/{course}/runs: a draft Run with a new code. The
// creator gets author and course_moderator on it. A repo.create Job makes
// its repository, empty or a copy of fork_of. 201 with the Run and job.
func (h *Handlers) Create(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var body createBody
	if _, err := web.ReadBody(r, &body, false, web.MediaJSON); err != nil {
		return err
	}
	if body.Name == nil {
		return web.InvalidField("/name", "Required.")
	}
	f := fields{
		Name: *body.Name, StartsAt: timePtr(body.StartsAt), EndsAt: timePtr(body.EndsAt),
		EnrolOpensAt: timePtr(body.EnrolOpensAt), EnrolClosesAt: timePtr(body.EnrolClosesAt),
		Capacity: body.Capacity, AccessMode: "closed", AccessAudience: body.AccessAudience,
		Meta: body.Meta,
	}
	if body.AccessMode != nil {
		f.AccessMode = *body.AccessMode
	}
	if f.Meta == nil {
		f.Meta = map[string]any{}
	}
	if len(body.CertificateRules) > 0 && string(body.CertificateRules) != "null" {
		f.CertificateRules = body.CertificateRules
	}
	errs := append(f.check(false), checkClientMeta(f.Meta)...)
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var runID, jobID string
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		c, err := catalogue.FindCourse(ctx, tx, r.PathValue("course"), true)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such course.")
		}
		if err != nil {
			return err
		}
		ok, err := authz.Allowed(ctx, tx, caller.ID, "run.create", c.Chain())
		if err != nil {
			return err
		}
		if !ok {
			visible, err := catalogue.CourseVisible(ctx, tx, caller.ID, c)
			if err != nil {
				return err
			}
			if !visible {
				return web.Problem(web.NotFound, "No such course.")
			}
			return web.Problem(web.Forbidden, "You may not create runs in this course.")
		}

		params := map[string]any{"fork_of": nil}
		if body.ForkOf != nil && *body.ForkOf != "" {
			src, err := catalogue.FindRun(ctx, tx, *body.ForkOf, false)
			if err != nil && !db.NotFound(err) {
				return err
			}
			allowed := false
			if err == nil {
				if allowed, err = authz.Allowed(ctx, tx, caller.ID, "repo.read", src.Chain()); err != nil {
					return err
				}
			}
			if !allowed {
				// Unknown and unreadable look the same _(assumed)_.
				return web.Problem(web.Forbidden, "You may not read the repository of that run.").
					With("errors", []web.FieldError{{Pointer: "/fork_of", Message: "Not a run whose repository you may read."}})
			}
			params["fork_of"] = src.ID
		}

		// Codes are 3 hex digits, unique in the Course. The lowest free one
		// from 001 is taken _(assumed)_. The Course row lock serialises this.
		var code string
		err = tx.QueryRow(ctx, `
			SELECT lpad(to_hex(n), 3, '0') FROM generate_series(1, 4095) AS n
			 WHERE lpad(to_hex(n), 3, '0') NOT IN (SELECT code FROM run WHERE course_id = $1)
			 ORDER BY n LIMIT 1`, c.ID).Scan(&code)
		if db.NotFound(err) {
			return web.Problem(web.Validation, "This course has no run codes left.")
		}
		if err != nil {
			return err
		}
		meta, _ := json.Marshal(f.Meta)
		err = tx.QueryRow(ctx, `
			INSERT INTO run (course_id, org_id, code, name, starts_at, ends_at, enrol_opens_at, enrol_closes_at,
			                 capacity, access_mode, access_audience, certificate_rules, meta)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
			c.ID, c.OrgID, code, strings.TrimSpace(f.Name), f.StartsAt, f.EndsAt, f.EnrolOpensAt, f.EnrolClosesAt,
			f.Capacity, f.AccessMode, f.AccessAudience, nullJSON(f.CertificateRules), meta).Scan(&runID)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "run.create", ObjectType: "run", ObjectID: runID,
			OrgID: c.OrgID, RunID: runID, Detail: map[string]any{"code": code, "name": strings.TrimSpace(f.Name), "fork_of": params["fork_of"]},
		}); err != nil {
			return err
		}
		// The creator gets author and course_moderator on the new Run. Core's
		// grant_run_creator gives both and writes the AuditEvents.
		if _, err := tx.Exec(ctx, `SELECT grant_run_creator($1, nullif($2, '')::inet, nullif($3, ''))`,
			runID, web.ClientIP(ctx), web.RequestID(ctx)); err != nil {
			return err
		}
		for _, role := range []string{"author", "course_moderator"} {
			if err := jobs.SyncRepoGrant(ctx, tx, caller.ID, caller.ID, role, "run", runID); err != nil {
				return err
			}
		}
		jobID, err = jobs.Insert(ctx, tx, jobs.New{Kind: jobs.RepoCreate, CreatedBy: caller.ID, RunID: runID, Params: params})
		return err
	})
	if err != nil {
		return err
	}
	return h.respond(w, r, http.StatusCreated, runID, jobID)
}

// ---- GET /runs ----

// List is GET /runs?status=&org=&course=: the Runs the caller works on,
// in any status, newest first. A Run is listed when the caller holds
// run.write, run.approve or run.takedown on it.
func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	q := r.URL.Query()
	status, org, course := q.Get("status"), q.Get("org"), q.Get("course")
	if status != "" && !contains(allStatuses, status) {
		return web.InvalidField("?status", "One of %s.", strings.Join(allStatuses, ", "))
	}
	if org != "" && !catalogue.IsUUID(org) {
		return web.InvalidField("?org", "An Org id (UUID).")
	}
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "runs|"+caller.ID+"|status="+status+"|org="+org+"|course="+course, max)
	if err != nil {
		return err
	}
	args := []any{caller.ID, pg.Limit + 1}
	where := []string{`(` + accessExpr("run.write") + ` OR ` + accessExpr("run.approve") + ` OR ` + accessExpr("run.takedown") + `)`}
	if status != "" {
		args = append(args, status)
		where = append(where, "ru.status = $"+strconv.Itoa(len(args)))
	}
	if org != "" {
		args = append(args, org)
		where = append(where, "ru.org_id = $"+strconv.Itoa(len(args)))
	}
	if course != "" {
		args = append(args, course)
		n := strconv.Itoa(len(args))
		if catalogue.IsUUID(course) {
			where = append(where, "c.id = $"+n)
		} else {
			where = append(where, "c.slug = $"+n)
		}
	}
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		where = append(where, "(ru.created_at, ru.id::text) < ($"+strconv.Itoa(len(args)-1)+", $"+strconv.Itoa(len(args))+")")
	}
	rows, err := h.Pool.Query(ctx, catalogue.RunSelect+` WHERE `+strings.Join(where, " AND ")+`
		 ORDER BY ru.created_at DESC, ru.id::text DESC LIMIT $2`, args...)
	if err != nil {
		return err
	}
	list, err := catalogue.ScanRuns(rows)
	if err != nil {
		return err
	}
	rd, err := catalogue.LoadRenderer(ctx, h.Pool, h.PublicBaseURL)
	if err != nil {
		return err
	}
	out := make([]catalogue.RunJSON, len(list))
	keys := map[string]time.Time{}
	for i, ru := range list {
		v, err := catalogue.ViewFor(ctx, h.Pool, caller.ID, ru)
		if err != nil {
			return err
		}
		out[i] = rd.RenderRun(ru, v)
		keys[ru.ID] = ru.CreatedAt
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(j catalogue.RunJSON) []string {
		return []string{keys[j.ID].Format(time.RFC3339Nano), j.ID}
	}))
}

func accessExpr(permission string) string {
	return `access_check($1, '` + permission + `', ` + authz.RunChainSQL("ru.id", "ru.course_id", "ru.org_id") + `)`
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---- PATCH /runs/{run} ----

var dateFields = []string{"starts_at", "ends_at", "enrol_opens_at", "enrol_closes_at"}

func (f *fields) date(name string) **time.Time {
	switch name {
	case "starts_at":
		return &f.StartsAt
	case "ends_at":
		return &f.EndsAt
	case "enrol_opens_at":
		return &f.EnrolOpensAt
	default:
		return &f.EnrolClosesAt
	}
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func fmtTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ist.Format(*t)
}

// mergePatch applies an RFC 7396 merge patch to an object.
func mergePatch(target, patch map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range target {
		out[k] = v
	}
	for k, v := range patch {
		if v == nil {
			delete(out, k)
			continue
		}
		if pm, ok := v.(map[string]any); ok {
			tm, _ := out[k].(map[string]any)
			out[k] = mergePatch(tm, pm)
			continue
		}
		out[k] = v
	}
	return out
}

// applyPatch applies the body to f and lists what changed, as field to
// {old, new}. It returns validation errors for bad members.
func applyPatch(f *fields, body map[string]json.RawMessage) (map[string]any, []web.FieldError) {
	changed := map[string]any{}
	var errs []web.FieldError
	bad := func(k, m string) { errs = append(errs, web.FieldError{Pointer: "/" + k, Message: m}) }
	isNull := func(v json.RawMessage) bool { return strings.TrimSpace(string(v)) == "null" }
	for k, v := range body {
		switch k {
		case "name":
			var s string
			if json.Unmarshal(v, &s) != nil {
				bad(k, "A string.")
				continue
			}
			s = strings.TrimSpace(s)
			if s != f.Name {
				changed[k] = map[string]any{"old": f.Name, "new": s}
				f.Name = s
			}
		case "starts_at", "ends_at", "enrol_opens_at", "enrol_closes_at":
			var t *time.Time
			if !isNull(v) {
				var it ist.Time
				if err := json.Unmarshal(v, &it); err != nil {
					bad(k, "A timestamp with an offset, for example 2027-01-10T09:00:00+05:30, or null.")
					continue
				}
				tv := it.Time
				t = &tv
			}
			p := f.date(k)
			if !sameTime(*p, t) {
				changed[k] = map[string]any{"old": fmtTime(*p), "new": fmtTime(t)}
				*p = t
			}
		case "capacity":
			var c *int
			if !isNull(v) {
				var n int
				if json.Unmarshal(v, &n) != nil {
					bad(k, "A whole number, or null.")
					continue
				}
				c = &n
			}
			if !reflect.DeepEqual(c, f.Capacity) {
				changed[k] = map[string]any{"old": f.Capacity, "new": c}
				f.Capacity = c
			}
		case "access_mode":
			var s string
			if json.Unmarshal(v, &s) != nil {
				bad(k, "One of open, preview, closed.")
				continue
			}
			if s != f.AccessMode {
				changed[k] = map[string]any{"old": f.AccessMode, "new": s}
				f.AccessMode = s
			}
		case "access_audience":
			var a *string
			if !isNull(v) {
				var s string
				if json.Unmarshal(v, &s) != nil {
					bad(k, "One of all, run_auditor, or null.")
					continue
				}
				a = &s
			}
			if !reflect.DeepEqual(a, f.AccessAudience) {
				changed[k] = map[string]any{"old": f.AccessAudience, "new": a}
				f.AccessAudience = a
			}
		case "certificate_rules":
			var nv json.RawMessage
			if !isNull(v) {
				nv = v
			}
			if string(nv) != string(f.CertificateRules) {
				changed[k] = map[string]any{"old": f.CertificateRules, "new": nv}
				f.CertificateRules = nv
			}
		case "meta":
			var m map[string]any
			if json.Unmarshal(v, &m) != nil || m == nil {
				bad(k, "An object (merge patch).")
				continue
			}
			if e := checkClientMeta(m); len(e) > 0 {
				errs = append(errs, e...)
				continue
			}
			nm := mergePatch(f.Meta, m)
			if !reflect.DeepEqual(nm, f.Meta) {
				keys := []string{}
				for mk := range m {
					keys = append(keys, mk)
				}
				changed[k] = map[string]any{"keys": keys}
				f.Meta = nm
			}
		default:
			bad(k, "Unknown field, or one that cannot be changed.")
		}
	}
	return changed, errs
}

// Patch is PATCH /runs/{run} (api.md section 5.4, PATCH rules). It takes
// If-Match. A date change moves the status of a Run past approval, also
// backward, and every date change is kept in meta.date_history. A change
// of access starts run.rebuild_public; the 200 then carries the job.
func (h *Handlers) Patch(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var body map[string]json.RawMessage
	if _, err := web.ReadBody(r, &body, false, web.MediaMergePatch, web.MediaJSON); err != nil {
		return err
	}
	if body == nil {
		return web.Problem(web.MalformedRequest, "The body must be a JSON object.")
	}
	var runID, jobID string
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		ru, err := catalogue.VisibleRun(ctx, tx, caller.ID, r.PathValue("run"), true)
		if err != nil {
			return err
		}
		runID = ru.ID
		ok, err := authz.Allowed(ctx, tx, caller.ID, "run.write", ru.Chain())
		if err != nil {
			return err
		}
		if !ok {
			return web.Problem(web.Forbidden, "You may not change this run.")
		}
		if err := web.CheckIfMatch(r, web.ETag(ru.ID, ru.UpdatedAt)); err != nil {
			return err
		}
		f := fieldsOf(ru)
		changed, errs := applyPatch(&f, body)
		errs = append(errs, f.check(dateMoving(ru.Status))...)
		if len(errs) > 0 {
			return web.Invalid(errs...)
		}
		if len(changed) == 0 {
			return nil
		}

		now := time.Now()
		dateChanged := false
		history, _ := f.Meta["date_history"].([]any)
		for _, df := range dateFields {
			if c, ok := changed[df].(map[string]any); ok {
				dateChanged = true
				history = append(history, map[string]any{
					"field": df, "old": c["old"], "new": c["new"],
					"by": map[string]any{"id": caller.ID}, "at": ist.Format(now),
				})
			}
		}
		if dateChanged {
			f.Meta["date_history"] = history
		}
		status := ru.Status
		if dateChanged && dateMoving(ru.Status) {
			status = Implied(f.dates(), now)
		}

		meta, _ := json.Marshal(f.Meta)
		if _, err := tx.Exec(ctx, `
			UPDATE run SET name = $2, starts_at = $3, ends_at = $4, enrol_opens_at = $5, enrol_closes_at = $6,
			       capacity = $7, access_mode = $8, access_audience = $9, certificate_rules = $10, meta = $11,
			       status = $12
			 WHERE id = $1`,
			ru.ID, f.Name, f.StartsAt, f.EndsAt, f.EnrolOpensAt, f.EnrolClosesAt, f.Capacity,
			f.AccessMode, f.AccessAudience, nullJSON(f.CertificateRules), meta, status); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "run.update", ObjectType: "run", ObjectID: ru.ID,
			OrgID: ru.OrgID, RunID: ru.ID, Detail: map[string]any{"changed": changed},
		}); err != nil {
			return err
		}
		if err := jobs.SyncRepoRun(ctx, tx, caller.ID, ru.ID, ru.Status, status); err != nil {
			return err
		}
		if status != ru.Status {
			if err := audit.Write(ctx, tx, audit.Event{
				Actor: caller.ID, Action: "run.move", ObjectType: "run", ObjectID: ru.ID,
				OrgID: ru.OrgID, RunID: ru.ID, Detail: map[string]any{"from": ru.Status, "to": status, "cause": "date change"},
			}); err != nil {
				return err
			}
		}
		_, modeChanged := changed["access_mode"]
		_, audienceChanged := changed["access_audience"]
		if modeChanged || audienceChanged {
			jobID, err = jobs.Insert(ctx, tx, jobs.New{
				Kind: jobs.RunRebuildPublic, CreatedBy: caller.ID, RunID: ru.ID,
				Params: map[string]any{
					"access_mode":     map[string]any{"old": ru.AccessMode, "new": f.AccessMode},
					"access_audience": map[string]any{"old": ru.AccessAudience, "new": f.AccessAudience},
				},
			})
		}
		return err
	})
	if err != nil {
		return err
	}
	return h.respond(w, r, http.StatusOK, runID, jobID)
}

// ---- State actions ----

type reasonBody struct {
	Reason string `json:"reason"`
}

func readReason(r *http.Request) (string, error) {
	var b reasonBody
	if _, err := web.ReadBody(r, &b, false, web.MediaJSON); err != nil {
		return "", err
	}
	s := strings.TrimSpace(b.Reason)
	if s == "" || len(s) > maxReasonLen {
		return "", web.InvalidField("/reason", "A reason of 1 to 2000 characters.")
	}
	return s, nil
}

func readEmpty(r *http.Request) error {
	_, err := web.ReadBody(r, &struct{}{}, true, web.MediaJSON)
	return err
}

// action is the shape of every state action: lock the visible Run, check
// one permission, then apply the change in the same transaction.
type action struct {
	permission string
	forbidden  string
	apply      func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, reason string) (jobID string, err error)
}

func (h *Handlers) act(w http.ResponseWriter, r *http.Request, a action, reason string) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var runID, jobID string
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		ru, err := catalogue.VisibleRun(ctx, tx, caller.ID, r.PathValue("run"), true)
		if err != nil {
			return err
		}
		runID = ru.ID
		ok, err := authz.Allowed(ctx, tx, caller.ID, a.permission, ru.Chain())
		if err != nil {
			return err
		}
		if !ok {
			return web.Problem(web.Forbidden, a.forbidden)
		}
		jobID, err = a.apply(ctx, tx, ru, caller.ID, reason)
		return err
	})
	if err != nil {
		return err
	}
	return h.respond(w, r, http.StatusOK, runID, jobID)
}

func invalid(ru *catalogue.Run, verb string, from ...string) *web.Error {
	return web.Problem(web.InvalidTransition,
		"Only a run in "+strings.Join(from, " or ")+" can be "+verb+". This one is "+ru.Status+".").
		With("status", ru.Status)
}

func setStatus(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, to, actor, auditAction string, detail map[string]any) error {
	if _, err := tx.Exec(ctx, `UPDATE run SET status = $2 WHERE id = $1`, ru.ID, to); err != nil {
		return err
	}
	if err := jobs.SyncRepoRun(ctx, tx, actor, ru.ID, ru.Status, to); err != nil {
		return err
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["from"], detail["to"] = ru.Status, to
	return audit.Write(ctx, tx, audit.Event{
		Actor: actor, Action: auditAction, ObjectType: "run", ObjectID: ru.ID,
		OrgID: ru.OrgID, RunID: ru.ID, Detail: detail,
	})
}

// Submit is POST /runs/{run}/submit: draft to submitted.
func (h *Handlers) Submit(w http.ResponseWriter, r *http.Request) error {
	if err := readEmpty(r); err != nil {
		return err
	}
	return h.act(w, r, action{
		permission: "run.submit", forbidden: "You may not submit this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, _ string) (string, error) {
			if ru.Status != "draft" {
				return "", invalid(ru, "submitted", "draft")
			}
			return "", setStatus(ctx, tx, ru, "submitted", actor, "run.submit", nil)
		},
	}, "")
}

// Approve is POST /runs/{run}/approve: draft or submitted to the status the
// dates imply (scheduled, or later for a late approval). Needs current_rev
// of 1 or more and the dates, else 409 with missing. A run.rebuild_public Job
// makes the public copy.
func (h *Handlers) Approve(w http.ResponseWriter, r *http.Request) error {
	if err := readEmpty(r); err != nil {
		return err
	}
	return h.act(w, r, action{
		permission: "run.approve", forbidden: "You may not approve this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, _ string) (string, error) {
			if ru.Status != "draft" && ru.Status != "submitted" {
				return "", invalid(ru, "approved", "draft", "submitted")
			}
			if m := MissingForApproval(ru.CurrentRev, DatesOf(ru)); len(m) > 0 {
				return "", web.Problem(web.InvalidTransition, "The run is not ready for approval.").With("missing", m)
			}
			to := Implied(DatesOf(ru), time.Now())
			if _, err := tx.Exec(ctx, `UPDATE run SET approved_by = $2, approved_at = now() WHERE id = $1`, ru.ID, actor); err != nil {
				return "", err
			}
			if err := setStatus(ctx, tx, ru, to, actor, "run.approve", nil); err != nil {
				return "", err
			}
			// A Run that nobody could see has no public copy yet, also not of its teasers.
			return jobs.Insert(ctx, tx, jobs.New{Kind: jobs.RunRebuildPublic, CreatedBy: actor, RunID: ru.ID,
				Params: map[string]any{"cause": "approve"}})
		},
	}, "")
}

// Reject is POST /runs/{run}/reject: submitted to draft, with a reason.
// Each author of the Run gets a Notice holding the reason (api.md section
// 3, Rejection). When Forum is configured, a best-effort staff_note is also
// sent to POST /forum/api/v1/internal/notes after the transaction commits.
func (h *Handlers) Reject(w http.ResponseWriter, r *http.Request) error {
	reason, err := readReason(r)
	if err != nil {
		return err
	}
	var rejectedRun *catalogue.Run
	var rejectActor string
	err = h.act(w, r, action{
		permission: "run.reject", forbidden: "You may not reject this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, reason string) (string, error) {
			if ru.Status != "submitted" {
				return "", invalid(ru, "rejected", "submitted")
			}
			if err := setStatus(ctx, tx, ru, "draft", actor, "run.reject", map[string]any{"reason": reason}); err != nil {
				return "", err
			}
			cp := *ru
			rejectedRun = &cp
			rejectActor = actor
			text := "Run " + ru.Short() + " (" + ru.Name + ") was sent back to draft. Reason: " + reason
			return "", noticeAuthors(ctx, tx, ru, text)
		},
	}, reason)
	if err == nil && rejectedRun != nil && h.Forum != nil {
		h.notifyForumRejection(r.Context(), rejectedRun, rejectActor, reason)
	}
	return err
}

func (h *Handlers) notifyForumRejection(ctx context.Context, ru *catalogue.Run, actor, reason string) {
	var rawAudience []string
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('commons.user_id', '', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT user_id::text FROM forum_permission_holders('run.write', $1::uuid, $2::uuid, $3::uuid)`, ru.ID, ru.CourseID, ru.OrgID)
		if err != nil {
			return err
		}
		rawAudience, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		if h.Log != nil {
			h.Log.WarnContext(ctx, "forum rejection note: failed to read run authors", "run", ru.ID, "err", err)
		}
		return
	}
	audience := make([]string, 0, len(rawAudience))
	for _, id := range rawAudience {
		if id != actor {
			audience = append(audience, id)
		}
	}
	if len(audience) == 0 {
		return
	}
	if len(audience) > 50 {
		audience = audience[:50]
	}
	note := ForumNoteRequest{
		Run:      ru.ID,
		Author:   actor,
		Audience: audience,
		Title:    "Run rejected: " + ru.Short(),
		Body:     "Run " + ru.Short() + " (" + ru.Name + ") was sent back to draft.\n\nReason: " + reason,
	}
	if err := h.Forum.SendRejectionNote(ctx, note); err != nil && h.Log != nil {
		h.Log.WarnContext(ctx, "forum rejection note failed (Core Notice already sent)", "run", ru.ID, "err", err)
	}
}

// Archive is POST /runs/{run}/archive: closed to archived. Access does not
// change.
func (h *Handlers) Archive(w http.ResponseWriter, r *http.Request) error {
	if err := readEmpty(r); err != nil {
		return err
	}
	return h.act(w, r, action{
		permission: "run.write", forbidden: "You may not archive this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, _ string) (string, error) {
			if ru.Status != "closed" {
				return "", invalid(ru, "archived", "closed")
			}
			return "", setStatus(ctx, tx, ru, "archived", actor, "run.archive", nil)
		},
	}, "")
}

// Suspend is POST /runs/{run}/suspend, the kill-switch (flow 5). The status
// is kept in meta.suspended_from. A run.purge Job removes the public copy
// and purges the CDN. Enrolled learners get a Notice.
func (h *Handlers) Suspend(w http.ResponseWriter, r *http.Request) error {
	reason, err := readReason(r)
	if err != nil {
		return err
	}
	return h.act(w, r, action{
		permission: "run.takedown", forbidden: "You may not suspend this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, reason string) (string, error) {
			if ru.Status == "draft" || ru.Status == "suspended" {
				return "", web.Problem(web.InvalidTransition, "A run in draft or suspended cannot be suspended. This one is "+ru.Status+".").
					With("status", ru.Status)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE run SET meta = meta || jsonb_build_object('suspended_from', status::text) WHERE id = $1`, ru.ID); err != nil {
				return "", err
			}
			jobID, err := jobs.Insert(ctx, tx, jobs.New{Kind: jobs.RunPurge, CreatedBy: actor, RunID: ru.ID,
				Params: map[string]any{"prefix": "public/runs/" + ru.ID + "/"}})
			if err != nil {
				return "", err
			}
			if err := setStatus(ctx, tx, ru, "suspended", actor, "run.suspend", map[string]any{"reason": reason, "job": jobID}); err != nil {
				return "", err
			}
			return jobID, noticeLearners(ctx, tx, ru, "Run "+ru.Short()+" ("+ru.Name+") is paused.")
		},
	}, reason)
}

// Restore is POST /runs/{run}/restore, the undo of suspend (flow 5). The
// status returns to meta.suspended_from, or to what the dates imply now. A
// run.rebuild_public Job rebuilds the public copy. Learners get a Notice.
func (h *Handlers) Restore(w http.ResponseWriter, r *http.Request) error {
	reason, err := readReason(r)
	if err != nil {
		return err
	}
	return h.act(w, r, action{
		permission: "run.restore", forbidden: "You may not restore this run.",
		apply: func(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, actor, reason string) (string, error) {
			if ru.Status != "suspended" {
				return "", invalid(ru, "restored", "suspended")
			}
			kept, _ := ru.Meta["suspended_from"].(string)
			if !contains(allStatuses, kept) || kept == "suspended" {
				return "", web.Problem(web.InvalidTransition, "The run does not record the status it was suspended from.")
			}
			to := RestoreTo(kept, DatesOf(ru), time.Now())
			if _, err := tx.Exec(ctx, `UPDATE run SET status = $2, meta = meta - 'suspended_from' WHERE id = $1`, ru.ID, to); err != nil {
				return "", err
			}
			if err := jobs.SyncRepoRun(ctx, tx, actor, ru.ID, ru.Status, to); err != nil {
				return "", err
			}
			jobID, err := jobs.Insert(ctx, tx, jobs.New{Kind: jobs.RunRebuildPublic, CreatedBy: actor, RunID: ru.ID,
				Params: map[string]any{"cause": "restore"}})
			if err != nil {
				return "", err
			}
			if err := audit.Write(ctx, tx, audit.Event{
				Actor: actor, Action: "run.restore", ObjectType: "run", ObjectID: ru.ID, OrgID: ru.OrgID, RunID: ru.ID,
				Detail: map[string]any{"reason": reason, "from": "suspended", "kept": kept, "to": to, "job": jobID},
			}); err != nil {
				return "", err
			}
			return jobID, noticeLearners(ctx, tx, ru, "Run "+ru.Short()+" ("+ru.Name+") is available again.")
		},
	}, reason)
}

// ---- Notices ----

// noticeLearners writes a run Notice for each learner in the Run, not those
// who withdrew or were removed, through Core's notify_run_learners. Only a
// caller who may suspend or restore the Run may call it. api.md section 3
// sends many-recipient Notices through a notice.fanout Job, but Core's job
// table has no such kind yet, so they are written in the same transaction
// _(stop-gap)_.
func noticeLearners(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, text string) error {
	_, err := tx.Exec(ctx, `SELECT notify_run_learners($1, $2)`, ru.ID, text)
	return err
}

// noticeAuthors writes a run Notice for each holder of author on the Run,
// at Run, Course or Org scope (api.md section 3, Producers: "Holders of
// author on the Run"), through Core's notify_run_authors. Only a caller who
// may reject the Run may call it.
func noticeAuthors(ctx context.Context, tx pgx.Tx, ru *catalogue.Run, text string) error {
	_, err := tx.Exec(ctx, `SELECT notify_run_authors($1, $2)`, ru.ID, text)
	return err
}
