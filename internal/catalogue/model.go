// Package catalogue serves Orgs, Courses and Runs for reading
// (commons docs/api.md sections 5.3 and 5.4).
package catalogue

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Run statuses. Current Runs are scheduled, enrolling and running; the
// archive adds closed and archived. draft, submitted and suspended are seen
// only by staff (api.md section 5.3, Catalogue rules; flow 5).
var (
	CurrentStatuses = []string{"scheduled", "enrolling", "running"}
	PublicStatuses  = []string{"scheduled", "enrolling", "running", "closed", "archived"}
	// StaffPermissions see a Run in any status (api.md section 2, State conditions).
	StaffPermissions = []string{"run.write", "run.approve", "run.takedown"}
)

// IsPublicStatus says whether people who are not staff can see a Run in this status.
func IsPublicStatus(s string) bool {
	for _, p := range PublicStatuses {
		if p == s {
			return true
		}
	}
	return false
}

// Address patterns (api.md section 1, Ids and addressing).
var (
	uuidPattern     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	runShortPattern = regexp.MustCompile(`^([0-9a-f]{3})-([0-9a-f]{3})$`)
	codePattern     = regexp.MustCompile(`^[0-9a-f]{3}$`)
)

// IsUUID reports a lowercase 8-4-4-4-12 UUID.
func IsUUID(s string) bool { return uuidPattern.MatchString(s) }

// Run is one run row with its Course and Org.
type Run struct {
	ID               string
	Code             string
	CourseID         string
	CourseCode       string
	CourseSlug       string
	CourseTitle      string
	OrgID            string
	OrgName          string
	Name             string
	Status           string
	StartsAt         *time.Time
	EndsAt           *time.Time
	EnrolOpensAt     *time.Time
	EnrolClosesAt    *time.Time
	Capacity         *int
	AccessMode       string
	AccessAudience   *string
	S3Prefix         string // s3_prefix of the current revision; "" if it has none
	CurrentRev       *int
	CertificateRules json.RawMessage
	Meta             map[string]any
	ApprovedBy       *string
	ApprovedAt       *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
	// What the current revision holds, for public_base.
	hasItem, hasTeaser, hasPreview bool
}

// Short is the Run's short form, ccc-rrr.
func (r *Run) Short() string { return r.CourseCode + "-" + r.Code }

// RevisionPrefix is where a revision's files are: its s3_prefix, or the
// layout of data-model.md where it has none.
func RevisionPrefix(runID string, rev int, s3Prefix string) string {
	if s3Prefix == "" {
		return "runs/" + runID + "/" + strconv.Itoa(rev) + "/"
	}
	return strings.TrimSuffix(s3Prefix, "/") + "/"
}

// PublicPrefix is where the public copy of those files is. It follows the
// files, not rev_no, so a schedule revision, which keeps the s3_prefix of the
// one it copies, also keeps its public copy _(assumed)_.
func PublicPrefix(runID string, rev int, s3Prefix string) string {
	return "public/" + RevisionPrefix(runID, rev, s3Prefix)
}

// Chain is the Run's scope chain for permission checks.
func (r *Run) Chain() []authz.Scope { return authz.RunChain(r.ID, r.CourseID, r.OrgID) }

const runSelect = `
	SELECT ru.id, ru.code, c.id, c.code, c.slug, c.title, o.id, o.name, ru.name, ru.status,
	       ru.starts_at, ru.ends_at, ru.enrol_opens_at, ru.enrol_closes_at, ru.capacity,
	       ru.access_mode, ru.access_audience, ru.current_rev, ru.certificate_rules, ru.meta,
	       ru.approved_by::text, ru.approved_at, ru.created_at, ru.updated_at,
	       coalesce(ru.revisions -> (ru.current_rev - 1) ->> 's3_prefix', ''),
	       -- Whether the current revision has, among items not hidden: any, a
	       -- teaser, a preview item. An item with no manifest entry has no flags.
	       (SELECT ARRAY[
	                 coalesce(bool_or(m.flags ->> 'hidden' IS DISTINCT FROM 'true'), false),
	                 coalesce(bool_or(m.flags ->> 'hidden' IS DISTINCT FROM 'true' AND m.flags ->> 'teaser' = 'true'), false),
	                 coalesce(bool_or(m.flags ->> 'hidden' IS DISTINCT FROM 'true' AND m.flags ->> 'preview' = 'true'), false)]
	          FROM jsonb_array_elements_text(ru.revisions -> (ru.current_rev - 1) -> 'item_ids') AS i(id)
	          LEFT JOIN LATERAL (
	                 SELECT x -> 'flags' AS flags
	                   FROM jsonb_path_query(ru.revisions -> (ru.current_rev - 1), '$.manifest.items[*]') AS x
	                  WHERE x ->> 'item_id' = i.id
	                  LIMIT 1) m ON true)
	  FROM run ru
	  JOIN course c ON c.id = ru.course_id
	  JOIN org o ON o.id = ru.org_id`

func scanRun(row pgx.Row) (*Run, error) {
	var r Run
	var meta []byte
	var holds []bool
	err := row.Scan(&r.ID, &r.Code, &r.CourseID, &r.CourseCode, &r.CourseSlug, &r.CourseTitle,
		&r.OrgID, &r.OrgName, &r.Name, &r.Status, &r.StartsAt, &r.EndsAt, &r.EnrolOpensAt,
		&r.EnrolClosesAt, &r.Capacity, &r.AccessMode, &r.AccessAudience, &r.CurrentRev,
		&r.CertificateRules, &meta, &r.ApprovedBy, &r.ApprovedAt, &r.CreatedAt, &r.UpdatedAt,
		&r.S3Prefix, &holds)
	if err != nil {
		return nil, err
	}
	r.hasItem, r.hasTeaser, r.hasPreview = holds[0], holds[1], holds[2]
	if json.Unmarshal(meta, &r.Meta) != nil || r.Meta == nil {
		r.Meta = map[string]any{}
	}
	return &r, nil
}

func scanRuns(rows pgx.Rows) ([]*Run, error) {
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FindRun resolves a {run} path value: a UUID or ccc-rrr. It does not check
// visibility. pgx.ErrNoRows if there is none.
func FindRun(ctx context.Context, q db.Q, ref string, forUpdate bool) (*Run, error) {
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE OF ru"
	}
	if IsUUID(ref) {
		return scanRun(q.QueryRow(ctx, runSelect+` WHERE ru.id = $1`+lock, ref))
	}
	if m := runShortPattern.FindStringSubmatch(ref); m != nil {
		return scanRun(q.QueryRow(ctx, runSelect+` WHERE c.code = $1 AND ru.code = $2`+lock, m[1], m[2]))
	}
	return nil, pgx.ErrNoRows
}

// CanSee applies the visibility rule: Runs in a public status are seen by
// anyone; draft, submitted and suspended only by holders of run.write,
// run.approve or run.takedown on them.
func CanSee(ctx context.Context, q db.Q, userID string, r *Run) (bool, error) {
	if IsPublicStatus(r.Status) {
		return true, nil
	}
	return authz.AnyOf(ctx, q, userID, StaffPermissions, r.Chain())
}

// VisibleRun finds a Run and returns 404 not-found if the caller may not
// see it. A hidden Run and a missing one look the same.
func VisibleRun(ctx context.Context, q db.Q, userID, ref string, forUpdate bool) (*Run, error) {
	r, err := FindRun(ctx, q, ref, forUpdate)
	if db.NotFound(err) {
		return nil, web.Problem(web.NotFound, "No such run.")
	}
	if err != nil {
		return nil, err
	}
	ok, err := CanSee(ctx, q, userID, r)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, web.Problem(web.NotFound, "No such run.")
	}
	return r, nil
}

// References (api.md section 1, References).
type OrgRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type CourseRef struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Code  string `json:"code"`
	Title string `json:"title"`
}

type RunRef struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Name  string `json:"name"`
}

type UserRef struct {
	ID string `json:"id"`
}

// Ref is the Run's reference object.
func (r *Run) Ref() RunRef { return RunRef{ID: r.ID, Short: r.Short(), Name: r.Name} }

// RunJSON is the Run object of api.md section 3. Members after Meta are
// present only for staff, so they use omitempty with pointer types.
type RunJSON struct {
	ID               string           `json:"id"`
	Code             string           `json:"code"`
	Short            string           `json:"short"`
	Course           CourseRef        `json:"course"`
	Org              OrgRef           `json:"org"`
	Name             string           `json:"name"`
	Status           string           `json:"status"`
	StartsAt         ist.Time         `json:"starts_at"`
	EndsAt           ist.Time         `json:"ends_at"`
	EnrolOpensAt     ist.Time         `json:"enrol_opens_at"`
	EnrolClosesAt    ist.Time         `json:"enrol_closes_at"`
	Capacity         *int             `json:"capacity"`
	AccessMode       string           `json:"access_mode"`
	AccessAudience   *string          `json:"access_audience"`
	CurrentRev       *int             `json:"current_rev"`
	PublicBase       *string          `json:"public_base"`
	Meta             map[string]any   `json:"meta"`
	CertificateRules *json.RawMessage `json:"certificate_rules,omitempty"`
	ApprovedBy       **UserRef        `json:"approved_by,omitempty"`
	ApprovedAt       *ist.Time        `json:"approved_at,omitempty"`
	RepoSSHURL       *string          `json:"repo_ssh_url,omitempty"`
	CreatedAt        *ist.Time        `json:"created_at,omitempty"`
	UpdatedAt        *ist.Time        `json:"updated_at,omitempty"`
}

// View holds what rendering a Run needs to know about the caller.
type View struct {
	// Staff: the caller holds run.write or run.approve on the Run. Staff see
	// certificate_rules, the whole meta, approved_by and approved_at.
	Staff bool
	// Writer: the caller holds run.write. Writers see repo_ssh_url.
	Writer bool
	// Summary renders a Run summary (in a Course's current_runs): no
	// certificate_rules, meta (but meta.language), approved_by, approved_at.
	Summary bool
}

// Renderer turns rows into API objects.
type Renderer struct {
	PublicBaseURL  string // the CDN host; "" when no public copy is served
	RepoSSHURLBase string // the repo_ssh_url_base setting; "" if unset
}

func publicMeta(meta map[string]any) map[string]any {
	out := map[string]any{}
	if l, ok := meta["language"]; ok {
		out["language"] = l
	}
	return out
}

// publicCopyHolds applies the public copy table of flow 3: teaser items for
// every Run, all items for open and audience all, and preview items too for
// preview and audience all. Hidden items are never in it.
func (r *Run) publicCopyHolds() bool {
	if r.hasTeaser {
		return true
	}
	if r.AccessAudience == nil || *r.AccessAudience != "all" {
		return false
	}
	return r.AccessMode == "open" && r.hasItem || r.AccessMode == "preview" && r.hasPreview
}

// RenderRun renders a Run for a caller.
func (rd Renderer) RenderRun(r *Run, v View) RunJSON {
	out := RunJSON{
		ID: r.ID, Code: r.Code, Short: r.Short(),
		Course:         CourseRef{ID: r.CourseID, Short: r.CourseSlug, Code: r.CourseCode, Title: r.CourseTitle},
		Org:            OrgRef{ID: r.OrgID, Name: r.OrgName},
		Name:           r.Name,
		Status:         r.Status,
		StartsAt:       ist.OfPtr(r.StartsAt),
		EndsAt:         ist.OfPtr(r.EndsAt),
		EnrolOpensAt:   ist.OfPtr(r.EnrolOpensAt),
		EnrolClosesAt:  ist.OfPtr(r.EnrolClosesAt),
		Capacity:       r.Capacity,
		AccessMode:     r.AccessMode,
		AccessAudience: r.AccessAudience,
		CurrentRev:     r.CurrentRev,
		Meta:           publicMeta(r.Meta),
	}
	// public_base is returned only when the public copy holds something (api.md
	// flow 3), once there is a revision and the Run is publicly visible.
	if rd.PublicBaseURL != "" && r.CurrentRev != nil && IsPublicStatus(r.Status) && r.publicCopyHolds() {
		s := rd.PublicBaseURL + "/" + PublicPrefix(r.ID, *r.CurrentRev, r.S3Prefix)
		out.PublicBase = &s
	}
	if v.Summary {
		return out
	}
	created, updated := ist.Of(r.CreatedAt), ist.Of(r.UpdatedAt)
	out.CreatedAt, out.UpdatedAt = &created, &updated
	if v.Staff {
		out.Meta = r.Meta
		rules := r.CertificateRules
		if rules == nil {
			rules = json.RawMessage("null")
		}
		out.CertificateRules = &rules
		var by *UserRef
		if r.ApprovedBy != nil {
			by = &UserRef{ID: *r.ApprovedBy}
		}
		out.ApprovedBy = &by
		at := ist.OfPtr(r.ApprovedAt)
		out.ApprovedAt = &at
	}
	if v.Writer && rd.RepoSSHURLBase != "" {
		// Not stored: the setting, then /<org_id>-<ccc>/<rrr>.git (api.md section 3).
		s := strings.TrimRight(rd.RepoSSHURLBase, "/") + "/" + r.OrgID + "-" + r.CourseCode + "/" + r.Code + ".git"
		out.RepoSSHURL = &s
	}
	return out
}

// ViewFor works out what the caller may see of a Run.
func ViewFor(ctx context.Context, q db.Q, userID string, r *Run) (View, error) {
	if userID == "" {
		return View{}, nil
	}
	writer, err := authz.Allowed(ctx, q, userID, "run.write", r.Chain())
	if err != nil {
		return View{}, err
	}
	staff := writer
	if !staff {
		if staff, err = authz.Allowed(ctx, q, userID, "run.approve", r.Chain()); err != nil {
			return View{}, err
		}
	}
	return View{Staff: staff, Writer: writer}, nil
}

// Course is a course row, for other packages.
type Course struct {
	ID      string
	OrgID   string
	OrgName string
	Code    string
	Slug    string
	Title   string
}

// Ref is the Course's reference object.
func (c *Course) Ref() CourseRef {
	return CourseRef{ID: c.ID, Short: c.Slug, Code: c.Code, Title: c.Title}
}

// Chain is the Course's scope chain.
func (c *Course) Chain() []authz.Scope { return authz.CourseChain(c.ID, c.OrgID) }

// FindCourse resolves a {course} path value, a UUID or a slug, without a
// visibility check. pgx.ErrNoRows if there is none. forUpdate locks the
// Course row, which serialises Run code allocation inside it.
func FindCourse(ctx context.Context, q db.Q, ref string, forUpdate bool) (*Course, error) {
	col := "c.slug"
	if IsUUID(ref) {
		col = "c.id"
	}
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE OF c"
	}
	var c Course
	err := q.QueryRow(ctx, `
		SELECT c.id, c.org_id, o.name, c.code, c.slug, c.title
		  FROM course c JOIN org o ON o.id = c.org_id
		 WHERE `+col+` = $1`+lock, ref).Scan(&c.ID, &c.OrgID, &c.OrgName, &c.Code, &c.Slug, &c.Title)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CourseVisible applies the Course visibility rule of GET /courses/{course}:
// a Run in a public status, or course.update on the Course.
func CourseVisible(ctx context.Context, q db.Q, userID string, c *Course) (bool, error) {
	var visible bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run WHERE course_id = $1 AND status = ANY($2))`,
		c.ID, PublicStatuses).Scan(&visible); err != nil {
		return false, err
	}
	if visible {
		return true, nil
	}
	return authz.Allowed(ctx, q, userID, "course.update", c.Chain())
}

// IsCurrentStatus reports scheduled, enrolling or running.
func IsCurrentStatus(s string) bool {
	for _, c := range CurrentStatuses {
		if c == s {
			return true
		}
	}
	return false
}

// RunSelect and ScanRun let other packages read Runs with the same columns.
const RunSelect = runSelect

// ScanRun reads one row of RunSelect.
func ScanRun(row pgx.Row) (*Run, error) { return scanRun(row) }

// ScanRuns reads all rows of RunSelect.
func ScanRuns(rows pgx.Rows) ([]*Run, error) { return scanRuns(rows) }
