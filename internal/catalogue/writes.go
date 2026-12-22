package catalogue

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

<<<<<<< HEAD
// fixedReserved is the minimum list of api.md section 1.
var fixedReserved = []string{"search", "new", "me", "admin", "api", "runs", "items", "settings", "courses", "orgs"}
=======
var minimumReservedSlugs = []string{"search", "new", "me", "admin", "api", "runs", "items", "settings", "courses", "orgs"}

func reservedSlug(ctx context.Context, q db.Q, slug string) (bool, error) {
	reserved := append([]string(nil), minimumReservedSlugs...)
	raw, err := settings.Raw(ctx, q, "reserved_slugs")
	if err != nil {
		return false, err
	}
	if len(raw) != 0 {
		var configured []string
		if err := json.Unmarshal(raw, &configured); err != nil {
			return false, err
		}
		reserved = append(reserved, configured...)
	}
	return slices.Contains(reserved, slug), nil
}
>>>>>>> 19b169b (24 bugs rectified)

func isNullJSON(b json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(b), []byte("null"))
}

// mergePatch applies an RFC 7396 merge patch to a map.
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

func randomHexCode() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:3]
}

// ---- Org writes ----

type createOrgReq struct {
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`
	ExternalRef *string `json:"external_ref"`
}

// CreateOrg is POST /orgs (api.md section 5.3). Requires org.create (platform).
func (h *Handlers) CreateOrg(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "org.create", []authz.Scope{authz.Platform})
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to create orgs.")
	}

	var req createOrgReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	name := strings.TrimSpace(req.Name)
	kind := strings.TrimSpace(req.Kind)
	var errs []web.FieldError
	if name == "" {
		errs = append(errs, web.FieldError{Pointer: "/name", Message: "Required."})
	}
	if kind == "" {
		errs = append(errs, web.FieldError{Pointer: "/kind", Message: "Required."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var out orgAdminJSON
	var updated time.Time
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var created time.Time
		if err := tx.QueryRow(ctx, `
			INSERT INTO org (name, kind, external_ref)
			VALUES ($1, $2, $3)
			RETURNING id, name, kind, external_ref, created_at, updated_at`,
			name, kind, req.ExternalRef,
		).Scan(&out.ID, &out.Name, &out.Kind, &out.ExternalRef, &created, &updated); err != nil {
			return err
		}
		out.CreatedAt, out.UpdatedAt = ist.Of(created), ist.Of(updated)

		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "org.create", ObjectType: "org", ObjectID: out.ID,
			OrgID: out.ID, Detail: map[string]any{"name": out.Name, "kind": out.Kind},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Location", "/api/v1/orgs/"+out.ID)
	w.Header().Set("ETag", web.ETag(out.ID, updated))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, out)
}

// PatchOrg is PATCH /orgs/{id} (api.md section 5.3).
// Requires org.update on the org and If-Match.
func (h *Handlers) PatchOrg(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	id := r.PathValue("id")
	if !IsUUID(id) {
		return web.Problem(web.NotFound, "No such org.")
	}

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "org.update", authz.OrgChain(id))
	if err != nil {
		return err
	}
	if !ok {
<<<<<<< HEAD
		// Orgs are public, so an existing one is not hidden.
		var exists bool
		if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org WHERE id = $1)`, id).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return web.Problem(web.Forbidden, "You may not change this org.")
		}
		return web.Problem(web.NotFound, "No such org.")
=======
		return web.Problem(web.Forbidden, "You may not update this Org.")
>>>>>>> 19b169b (24 bugs rectified)
	}

	var patch map[string]json.RawMessage
	if _, err := web.ReadBody(r, &patch, false, web.MediaMergePatch); err != nil {
		return err
	}

	var errs []web.FieldError
	set := map[string]any{}
	for k, v := range patch {
		p := "/" + k
		switch k {
		case "name":
			var s string
			if isNullJSON(v) || json.Unmarshal(v, &s) != nil || strings.TrimSpace(s) == "" {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be a non-empty string."})
				continue
			}
			set[k] = strings.TrimSpace(s)
		case "external_ref":
			if isNullJSON(v) {
				set[k] = nil
				continue
			}
			var s string
			if json.Unmarshal(v, &s) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be a string or null."})
				continue
			}
			set[k] = s
		default:
			errs = append(errs, web.FieldError{Pointer: p, Message: "Unknown or read-only field."})
		}
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var out orgAdminJSON
	var updated time.Time
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var curCreated, curUpdated time.Time
		if err := tx.QueryRow(ctx, `
			SELECT id, name, kind, external_ref, created_at, updated_at
			  FROM org WHERE id = $1 FOR UPDATE`, id,
		).Scan(&out.ID, &out.Name, &out.Kind, &out.ExternalRef, &curCreated, &curUpdated); err != nil {
			if db.NotFound(err) {
				return web.Problem(web.NotFound, "No such org.")
			}
			return err
		}
		if err := web.CheckIfMatch(r, web.ETag(out.ID, curUpdated)); err != nil {
			return err
		}
		if len(set) == 0 {
			updated = curUpdated
			out.CreatedAt, out.UpdatedAt = ist.Of(curCreated), ist.Of(curUpdated)
			return nil
		}

		cols := []string{}
		args := []any{out.ID}
		fields := []string{}
		for _, k := range []string{"name", "external_ref"} {
			if v, ok := set[k]; ok {
				args = append(args, v)
				cols = append(cols, k+" = $"+strconv.Itoa(len(args)))
				fields = append(fields, k)
			}
		}
		sql := "UPDATE org SET " + strings.Join(cols, ", ") +
			" WHERE id = $1 RETURNING id, name, kind, external_ref, created_at, updated_at"
		var created time.Time
		if err := tx.QueryRow(ctx, sql, args...).Scan(&out.ID, &out.Name, &out.Kind, &out.ExternalRef, &created, &updated); err != nil {
			return err
		}
		out.CreatedAt, out.UpdatedAt = ist.Of(created), ist.Of(updated)

		slices.Sort(fields)
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "org.update", ObjectType: "org", ObjectID: out.ID,
			OrgID: out.ID, Detail: map[string]any{"fields": fields},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("ETag", web.ETag(out.ID, updated))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, out)
}

// ---- Course writes ----

type createCourseReq struct {
	Slug    string         `json:"slug"`
	Title   string         `json:"title"`
	Summary string         `json:"summary"`
	Meta    map[string]any `json:"meta"`
}

// CreateCourse is POST /orgs/{id}/courses (api.md section 5.3).
// Requires course.create on the org.
func (h *Handlers) CreateCourse(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	orgID := r.PathValue("id")
	if !IsUUID(orgID) {
		return web.Problem(web.NotFound, "No such org.")
	}

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "course.create", authz.OrgChain(orgID))
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to create courses in this org.")
	}

	var req createCourseReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	slug := strings.TrimSpace(req.Slug)
	title := strings.TrimSpace(req.Title)
	var errs []web.FieldError
<<<<<<< HEAD
	var reserved []string
	raw, err := settings.Raw(ctx, h.Pool, "reserved_slugs")
	if err != nil {
		return err
	}
	_ = json.Unmarshal(raw, &reserved)
	switch {
	case !slugPattern.MatchString(slug) || len(slug) < 3 || len(slug) > 40:
		errs = append(errs, web.FieldError{Pointer: "/slug", Message: "3 to 40 lowercase letters, digits and hyphens, starting with a letter."})
	case slices.Contains(fixedReserved, slug) || slices.Contains(reserved, slug):
=======
	if !slugPattern.MatchString(slug) {
		errs = append(errs, web.FieldError{Pointer: "/slug", Message: "A lowercase letter followed by lowercase letters, digits, and hyphens (3 to 40 characters)."})
	} else if len(slug) < 3 || len(slug) > 40 {
		errs = append(errs, web.FieldError{Pointer: "/slug", Message: "3 to 40 characters."})
	} else if reserved, err := reservedSlug(ctx, h.Pool, slug); err != nil {
		return err
	} else if reserved {
>>>>>>> 19b169b (24 bugs rectified)
		errs = append(errs, web.FieldError{Pointer: "/slug", Message: "This slug is reserved."})
	}
	if title == "" {
		errs = append(errs, web.FieldError{Pointer: "/title", Message: "Required."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}
	if req.Meta == nil {
		req.Meta = map[string]any{}
	}
	metaRaw, err := json.Marshal(req.Meta)
	if err != nil {
		return err
	}

	var c *courseJSON
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org WHERE id = $1)`, orgID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return web.Problem(web.NotFound, "No such org.")
		}
		var slugTaken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM course WHERE slug = $1)`, slug).Scan(&slugTaken); err != nil {
			return err
		}
		if slugTaken {
			return web.InvalidField("/slug", "This slug is already in use.")
		}

		// Pick a free 3-hex course code.
		var code string
		for range 50 {
			cand := randomHexCode()
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM course WHERE code = $1)`, cand).Scan(&taken); err != nil {
				return err
			}
			if !taken {
				code = cand
				break
			}
		}
		if code == "" {
			return web.Problem(web.Internal, "Could not allocate a unique course code.")
		}

		var courseID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO course (org_id, code, slug, title, summary, meta)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb)
			RETURNING id`, orgID, code, slug, title, req.Summary, metaRaw).Scan(&courseID); err != nil {
			return err
		}
		c, err = scanCourse(tx.QueryRow(ctx, courseSelect+` WHERE c.id = $1`, courseID))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "course.create", ObjectType: "course", ObjectID: c.ID,
			OrgID: orgID, Detail: map[string]any{"code": c.Code, "slug": c.Slug, "title": c.Title},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Location", "/api/v1/courses/"+c.Slug)
	w.Header().Set("ETag", web.ETag(c.ID, c.updatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, c)
}

// PatchCourse is PATCH /courses/{course} (api.md section 5.3).
// Requires course.update on the course and If-Match.
func (h *Handlers) PatchCourse(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	ref := r.PathValue("course")

	col := "c.slug"
	if IsUUID(ref) {
		col = "c.id"
	}

	var patch map[string]json.RawMessage
	if _, err := web.ReadBody(r, &patch, false, web.MediaMergePatch); err != nil {
		return err
	}

	var errs []web.FieldError
	set := map[string]any{}
	for k, v := range patch {
		p := "/" + k
		switch k {
		case "title":
			var s string
			if isNullJSON(v) || json.Unmarshal(v, &s) != nil || strings.TrimSpace(s) == "" {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be a non-empty string."})
				continue
			}
			set[k] = strings.TrimSpace(s)
		case "summary":
			if isNullJSON(v) {
				set[k] = ""
				continue
			}
			var s string
			if json.Unmarshal(v, &s) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be a string."})
				continue
			}
			set[k] = s
		case "meta":
			if isNullJSON(v) {
				set[k] = map[string]any{}
				continue
			}
			var m map[string]any
			if json.Unmarshal(v, &m) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be an object."})
				continue
			}
			set[k] = m
		default:
			errs = append(errs, web.FieldError{Pointer: p, Message: "Unknown or read-only field."})
		}
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var c *courseJSON
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := scanCourse(tx.QueryRow(ctx, courseSelect+` WHERE `+col+` = $1 FOR UPDATE OF c`, ref))
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such course.")
		}
		if err != nil {
			return err
		}
		ok, err := authz.Allowed(ctx, tx, caller.ID, "course.update", authz.CourseChain(cur.ID, cur.Org.ID))
		if err != nil {
			return err
		}
		if !ok {
<<<<<<< HEAD
			visible, err := CourseVisible(ctx, tx, caller.ID, &Course{ID: cur.ID, OrgID: cur.Org.ID})
			if err != nil {
				return err
			}
			if visible {
				return web.Problem(web.Forbidden, "You may not change this course.")
			}
			return web.Problem(web.NotFound, "No such course.")
=======
			return web.Problem(web.Forbidden, "You may not update this Course.")
>>>>>>> 19b169b (24 bugs rectified)
		}
		if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.updatedAt)); err != nil {
			return err
		}
		if len(set) == 0 {
			c = cur
			return nil
		}

		if m, ok := set["meta"].(map[string]any); ok {
			merged := mergePatch(cur.Meta, m)
			raw, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			set["meta"] = raw
		}

		cols := []string{}
		args := []any{cur.ID}
		fields := []string{}
		for _, k := range []string{"title", "summary", "meta"} {
			if v, ok := set[k]; ok {
				args = append(args, v)
				if k == "meta" {
					cols = append(cols, k+" = $"+strconv.Itoa(len(args))+"::jsonb")
				} else {
					cols = append(cols, k+" = $"+strconv.Itoa(len(args)))
				}
				fields = append(fields, k)
			}
		}

		sql := "UPDATE course SET " + strings.Join(cols, ", ") + " WHERE id = $1"
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		c, err = scanCourse(tx.QueryRow(ctx, courseSelect+` WHERE c.id = $1`, cur.ID))
		if err != nil {
			return err
		}
		slices.Sort(fields)
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "course.update", ObjectType: "course", ObjectID: c.ID,
			OrgID: c.Org.ID, Detail: map[string]any{"fields": fields},
		})
	})
	if err != nil {
		return err
	}

	if err := h.attachCurrentRuns(ctx, []*courseJSON{c}); err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(c.ID, c.updatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, c)
}
