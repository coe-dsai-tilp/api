package catalogue

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves the catalogue.
type Handlers struct {
	Pool          *pgxpool.Pool
	Pager         *web.Pager
	PublicBaseURL string
}

func callerID(r *http.Request) string {
	if c := auth.Caller(r.Context()); c != nil {
		return c.User.ID
	}
	return ""
}

// cacheFor marks catalogue reads. Anonymous ones may be cached at the edge
// (api.md flow 3) for a short time _(max-age assumed)_. A signed-in caller
// may see more than the public, so theirs are private.
func cacheFor(w http.ResponseWriter, r *http.Request) {
	if callerID(r) == "" {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Add("Vary", "Authorization")
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
}

func (h *Handlers) renderer(ctx context.Context) (Renderer, error) {
	return LoadRenderer(ctx, h.Pool, h.PublicBaseURL)
}

// LoadRenderer makes a Renderer with the repo_ssh_url_base setting.
func LoadRenderer(ctx context.Context, q db.Q, publicBaseURL string) (Renderer, error) {
	rd := Renderer{PublicBaseURL: publicBaseURL}
	raw, err := settings.Raw(ctx, q, "repo_ssh_url_base")
	if err != nil {
		return rd, err
	}
	if raw != nil {
		_ = json.Unmarshal(raw, &rd.RepoSSHURLBase)
	}
	return rd, nil
}

func (h *Handlers) page(r *http.Request, bind string) (web.Page, error) {
	max, err := settings.Int(r.Context(), h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return web.Page{}, err
	}
	return h.Pager.Parse(r, bind, max)
}

<<<<<<< HEAD
// bodyPage is page for a search body.
=======
>>>>>>> 19b169b (24 bugs rectified)
func (h *Handlers) bodyPage(r *http.Request, b web.SearchBody, bind string) (web.Page, error) {
	max, err := settings.Int(r.Context(), h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return web.Page{}, err
	}
	return h.Pager.ParseBody(b.Limit, b.Cursor, bind, max)
}

// ---- Orgs ----

type orgJSON struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	CreatedAt ist.Time `json:"created_at"`
	UpdatedAt ist.Time `json:"updated_at"`
}

// orgAdminJSON adds external_ref for holders of org.update.
type orgAdminJSON struct {
	orgJSON
	ExternalRef *string `json:"external_ref"`
}

// ListOrgs is GET /orgs: all Orgs, by name. Public.
func (h *Handlers) ListOrgs(w http.ResponseWriter, r *http.Request) error {
	pg, err := h.page(r, "orgs")
	if err != nil {
		return err
	}
	var after []any
	cond := "true"
	if pg.After != nil {
		cond = "(name, id::text) > ($2, $3)"
		after = []any{pg.After[0], pg.After[1]}
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, name, kind, created_at, updated_at FROM org
		 WHERE `+cond+` ORDER BY name, id::text LIMIT $1`, append([]any{pg.Limit + 1}, after...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []orgJSON
	for rows.Next() {
		var o orgJSON
		var c, u time.Time
		if err := rows.Scan(&o.ID, &o.Name, &o.Kind, &c, &u); err != nil {
			return err
		}
		o.CreatedAt, o.UpdatedAt = ist.Of(c), ist.Of(u)
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cacheFor(w, r)
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(o orgJSON) []string { return []string{o.Name, o.ID} }))
}

// GetOrg is GET /orgs/{id}. external_ref is shown, possibly null, only to
// holders of org.update _(assumed)_; others do not get the member.
func (h *Handlers) GetOrg(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !IsUUID(id) {
		return web.Problem(web.NotFound, "No such org.")
	}
	var o orgJSON
	var ext *string
	var c, u time.Time
	err := h.Pool.QueryRow(r.Context(), `SELECT id, name, kind, external_ref, created_at, updated_at FROM org WHERE id = $1`, id).
		Scan(&o.ID, &o.Name, &o.Kind, &ext, &c, &u)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such org.")
	}
	if err != nil {
		return err
	}
	o.CreatedAt, o.UpdatedAt = ist.Of(c), ist.Of(u)
	canUpdate, err := authz.Allowed(r.Context(), h.Pool, callerID(r), "org.update", authz.OrgChain(o.ID))
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(o.ID, u))
	cacheFor(w, r)
	if canUpdate {
		return web.WriteJSON(w, http.StatusOK, orgAdminJSON{orgJSON: o, ExternalRef: ext})
	}
	return web.WriteJSON(w, http.StatusOK, o)
}

// ---- Courses ----

type courseJSON struct {
	ID          string         `json:"id"`
	Code        string         `json:"code"`
	Slug        string         `json:"slug"`
	Org         OrgRef         `json:"org"`
	Title       string         `json:"title"`
	Summary     string         `json:"summary"`
	Meta        map[string]any `json:"meta"`
	CurrentRuns []RunJSON      `json:"current_runs"`
	CreatedAt   ist.Time       `json:"created_at"`
	UpdatedAt   ist.Time       `json:"updated_at"`

	updatedAt time.Time
}

const courseSelect = `
	SELECT c.id, c.code, c.slug, c.title, c.summary, c.meta, c.created_at, c.updated_at, o.id, o.name
	  FROM course c JOIN org o ON o.id = c.org_id`

func scanCourse(row pgx.Row) (*courseJSON, error) {
	var c courseJSON
	var meta []byte
	var created time.Time
	if err := row.Scan(&c.ID, &c.Code, &c.Slug, &c.Title, &c.Summary, &meta, &created, &c.updatedAt, &c.Org.ID, &c.Org.Name); err != nil {
		return nil, err
	}
	if json.Unmarshal(meta, &c.Meta) != nil || c.Meta == nil {
		c.Meta = map[string]any{}
	}
	c.CreatedAt, c.UpdatedAt = ist.Of(created), ist.Of(c.updatedAt)
	c.CurrentRuns = []RunJSON{}
	return &c, nil
}

// attachCurrentRuns fills current_runs, as Run summaries, for each Course.
func (h *Handlers) attachCurrentRuns(ctx context.Context, courses []*courseJSON) error {
	if len(courses) == 0 {
		return nil
	}
	ids := make([]string, len(courses))
	byID := map[string]*courseJSON{}
	for i, c := range courses {
		ids[i] = c.ID
		byID[c.ID] = c
	}
	rows, err := h.Pool.Query(ctx, runSelect+`
		 WHERE ru.course_id = ANY($1::uuid[]) AND ru.status = ANY($2)
		 ORDER BY ru.starts_at NULLS LAST, ru.id`, ids, CurrentStatuses)
	if err != nil {
		return err
	}
	runs, err := scanRuns(rows)
	if err != nil {
		return err
	}
	rd, err := h.renderer(ctx)
	if err != nil {
		return err
	}
	for _, ru := range runs {
		c := byID[ru.CourseID]
		c.CurrentRuns = append(c.CurrentRuns, rd.RenderRun(ru, View{Summary: true}))
	}
	return nil
}

// likePattern escapes a search term for ILIKE.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// listCourses runs the catalogue query. orgID and q are optional filters.
// withHidden lets a holder of course.update see Courses with no current Run.
func (h *Handlers) listCourses(w http.ResponseWriter, r *http.Request, orgID, q string, withHidden bool) error {
	bind := "courses|org=" + orgID + "|q=" + q
	if withHidden {
		bind += "|user=" + callerID(r)
	}
	pg, err := h.page(r, bind)
	if err != nil {
		return err
	}
	args := []any{CurrentStatuses, pg.Limit + 1}
	where := []string{}
	visible := `EXISTS (SELECT 1 FROM run ru WHERE ru.course_id = c.id AND ru.status = ANY($1))`
	if withHidden && callerID(r) != "" {
		args = append(args, callerID(r))
		visible = "(" + visible + ` OR access_check($` + strconv.Itoa(len(args)) + `, 'course.update',
			ARRAY['course', 'org', 'platform'], ARRAY[c.id, c.org_id, NULL]::uuid[]))`
	}
	where = append(where, visible)
	if orgID != "" {
		args = append(args, orgID)
		where = append(where, "c.org_id = $"+strconv.Itoa(len(args)))
	}
	if q != "" {
		args = append(args, likePattern(q))
		n := strconv.Itoa(len(args))
		where = append(where, "(c.title ILIKE $"+n+" OR c.summary ILIKE $"+n+")")
	}
	if pg.After != nil {
		args = append(args, pg.After[0], pg.After[1])
		where = append(where, "(c.title, c.id::text) > ($"+strconv.Itoa(len(args)-1)+", $"+strconv.Itoa(len(args))+")")
	}
	rows, err := h.Pool.Query(r.Context(), courseSelect+` WHERE `+strings.Join(where, " AND ")+
		` ORDER BY c.title, c.id::text LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var courses []*courseJSON
	for rows.Next() {
		c, err := scanCourse(rows)
		if err != nil {
			return err
		}
		courses = append(courses, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := h.attachCurrentRuns(r.Context(), courses); err != nil {
		return err
	}
	cacheFor(w, r)
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, courses, func(c *courseJSON) []string { return []string{c.Title, c.ID} }))
}

// ListCourses is GET /courses and its bot subset GET /courses?org=&q=:
// visible Courses with a current Run, each with its current Runs, by title.
func (h *Handlers) ListCourses(w http.ResponseWriter, r *http.Request) error {
	org := r.URL.Query().Get("org")
	if org != "" && !IsUUID(org) {
		return web.InvalidField("?org", "An Org id (UUID).")
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		return web.InvalidField("?q", "At most 200 characters.")
	}
	return h.listCourses(w, r, org, q, false)
}

// ListOrgCourses is GET /orgs/{id}/courses. Holders of course.update also
// see Courses with no current Run (decided 2026-12-17).
func (h *Handlers) ListOrgCourses(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !IsUUID(id) {
		return web.Problem(web.NotFound, "No such org.")
	}
	var exists bool
	if err := h.Pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM org WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return web.Problem(web.NotFound, "No such org.")
	}
	return h.listCourses(w, r, id, "", true)
}

// findCourse resolves {course}: a UUID or a slug, never the 3-hex code. A
// Course is visible when it has a Run in a public status, or the caller
// holds course.update on it _(assumed: so unreleased Courses stay hidden)_.
func (h *Handlers) findCourse(ctx context.Context, ref, userID string) (*courseJSON, error) {
	// The 3-hex Course code is not an address (api.md section 1), so any
	// value that is not a UUID is looked up as a slug.
	col := "c.slug"
	if IsUUID(ref) {
		col = "c.id"
	}
	c, err := scanCourse(h.Pool.QueryRow(ctx, courseSelect+` WHERE `+col+` = $1`, ref))
	if db.NotFound(err) {
		return nil, web.Problem(web.NotFound, "No such course.")
	}
	if err != nil {
		return nil, err
	}
	var visible bool
	err = h.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM run WHERE course_id = $1 AND status = ANY($2))`, c.ID, PublicStatuses).Scan(&visible)
	if err != nil {
		return nil, err
	}
	if !visible {
		ok, err := authz.Allowed(ctx, h.Pool, userID, "course.update", authz.CourseChain(c.ID, c.Org.ID))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, web.Problem(web.NotFound, "No such course.")
		}
	}
	return c, nil
}

// GetCourse is GET /courses/{course}: the teaser page with current Runs.
func (h *Handlers) GetCourse(w http.ResponseWriter, r *http.Request) error {
	c, err := h.findCourse(r.Context(), r.PathValue("course"), callerID(r))
	if err != nil {
		return err
	}
	if err := h.attachCurrentRuns(r.Context(), []*courseJSON{c}); err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(c.ID, c.updatedAt))
	cacheFor(w, r)
	return web.WriteJSON(w, http.StatusOK, c)
}

// ListCourseRuns is GET /courses/{course}/runs?archive=true. Without
// archive, current Runs only; with it, every Run in a public status. Newest
// first. draft, submitted and suspended never appear.
func (h *Handlers) ListCourseRuns(w http.ResponseWriter, r *http.Request) error {
	c, err := h.findCourse(r.Context(), r.PathValue("course"), callerID(r))
	if err != nil {
		return err
	}
	statuses := CurrentStatuses
	archive := r.URL.Query().Get("archive")
	switch archive {
	case "", "false":
	case "true":
		statuses = PublicStatuses
	default:
		return web.InvalidField("?archive", "true or false.")
	}
	pg, err := h.page(r, "course-runs|"+c.ID+"|archive="+archive)
	if err != nil {
		return err
	}
	args := []any{c.ID, statuses, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		cond = " AND (ru.created_at, ru.id::text) < ($4, $5)"
	}
	rows, err := h.Pool.Query(r.Context(), runSelect+`
		 WHERE ru.course_id = $1 AND ru.status = ANY($2)`+cond+`
		 ORDER BY ru.created_at DESC, ru.id::text DESC LIMIT $3`, args...)
	if err != nil {
		return err
	}
	runs, err := scanRuns(rows)
	if err != nil {
		return err
	}
	rd, err := h.renderer(r.Context())
	if err != nil {
		return err
	}
	out := make([]RunJSON, len(runs))
	keys := map[string]time.Time{}
	for i, ru := range runs {
		v, err := ViewFor(r.Context(), h.Pool, callerID(r), ru)
		if err != nil {
			return err
		}
		out[i] = rd.RenderRun(ru, v)
		keys[ru.ID] = ru.CreatedAt
	}
	cacheFor(w, r)
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(j RunJSON) []string {
		return []string{keys[j.ID].Format(time.RFC3339Nano), j.ID}
	}))
}

func (h *Handlers) writeRun(w http.ResponseWriter, r *http.Request, ru *Run) error {
	v, err := ViewFor(r.Context(), h.Pool, callerID(r), ru)
	if err != nil {
		return err
	}
	rd, err := h.renderer(r.Context())
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(ru.ID, ru.UpdatedAt))
	cacheFor(w, r)
	return web.WriteJSON(w, http.StatusOK, rd.RenderRun(ru, v))
}

// GetRun is GET /runs/{run}, by UUID or ccc-rrr.
func (h *Handlers) GetRun(w http.ResponseWriter, r *http.Request) error {
	ru, err := VisibleRun(r.Context(), h.Pool, callerID(r), r.PathValue("run"), false)
	if err != nil {
		return err
	}
	return h.writeRun(w, r, ru)
}

// GetCourseRun is GET /courses/{course}/runs/{rrr}: the same Run object.
func (h *Handlers) GetCourseRun(w http.ResponseWriter, r *http.Request) error {
	c, err := h.findCourse(r.Context(), r.PathValue("course"), callerID(r))
	if err != nil {
		return err
	}
	rrr := r.PathValue("rrr")
	if !codePattern.MatchString(rrr) {
		return web.Problem(web.NotFound, "No such run.")
	}
	ru, err := VisibleRun(r.Context(), h.Pool, callerID(r), c.Code+"-"+rrr, false)
	if err != nil {
		return err
	}
	return h.writeRun(w, r, ru)
}
