// Package internalapi serves the calls other services make into Core
// (commons docs/api-internal.md section 4). They sit on the private network
// and are not in the public OpenAPI file, except GET /users/me/permissions,
// which uses the User's own token.
package internalapi

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves the internal calls.
type Handlers struct {
	Pool *pgxpool.Pool
}

// ---- GET /users/me/permissions ----

var permissionPattern = regexp.MustCompile(`^[a-z_]+\.[a-z_]+(:[a-z_]+)?$`)

type scopeRef struct {
	Type string  `json:"type"`
	ID   *string `json:"id"`
}

type permissionItem struct {
	Permission string   `json:"permission"`
	Scope      scopeRef `json:"scope"`
}

// Permissions is GET /users/me/permissions?names=a,b: the named permissions
// the caller holds, with roles expanded, and the scope of each grant. A
// suspended User gets an empty list, marked suspended (decided 2026-12-17;
// the shape is assumed), so the forum can still let them file grievances.
func (h *Handlers) Permissions(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	raw := r.URL.Query().Get("names")
	var names []string
	for _, n := range strings.Split(raw, ",") {
		if n = strings.TrimSpace(n); n != "" {
			if !permissionPattern.MatchString(n) {
				return web.InvalidField("?names", "Permission names look like post.read or role.grant:author.")
			}
			names = append(names, n)
		}
	}
	if len(names) == 0 || len(names) > 50 {
		return web.InvalidField("?names", "Give 1 to 50 permission names, separated by commas.")
	}
	w.Header().Set("Cache-Control", "private, no-store")
	suspended := caller.Status == identity.Suspended || caller.Status == identity.ErasurePending
	items := []permissionItem{}
	if suspended {
		return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "suspended": true})
	}
	rows, err := h.Pool.Query(ctx, `
		SELECT DISTINCT p.name, g.scope_type, g.scope_id::text
		  FROM role_grant g
		  JOIN role ro ON ro.id = g.role_id
		 CROSS JOIN LATERAL jsonb_array_elements_text(ro.permissions) AS p(name)
		 WHERE g.user_id = $1 AND p.name = ANY($2)
		   AND g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to)
		 ORDER BY 1, 2, 3`, caller.ID, names)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var it permissionItem
		if err := rows.Scan(&it.Permission, &it.Scope.Type, &it.Scope.ID); err != nil {
			return err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "suspended": false})
}

// ---- GET /internal/runs/{run}/scope ----

// RunScope is GET /internal/runs/{run}/scope, for the forum: the Org,
// Course and Run of a Run. An unknown Run is 404. The forum applies its own
// rules, so the Run's status does not hide it here _(assumed)_.
func (h *Handlers) RunScope(w http.ResponseWriter, r *http.Request) error {
	ru, err := catalogue.FindRun(r.Context(), h.Pool, r.PathValue("run"), false)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such run.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"run":    ru.Ref(),
		"course": catalogue.CourseRef{ID: ru.CourseID, Short: ru.CourseSlug, Code: ru.CourseCode, Title: ru.CourseTitle},
		"org":    catalogue.OrgRef{ID: ru.OrgID, Name: ru.OrgName},
	})
}

// ---- POST /internal/notices ----

type noticeBody struct {
	User string `json:"user"`
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

type noticeJSON struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	CreatedAt ist.Time `json:"created_at"`
	ReadAt    ist.Time `json:"read_at"`
}

// forumText is the Notice text. Core makes it from kind and ref, so the
// forum sends no personal data _(assumed)_. ref is kept with the Notice.
const forumText = "There is new activity for you in the forum."

var idemPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Notice is POST /internal/notices, for the forum: a Notice of kind forum
// to one User. It needs Idempotency-Key, because the forum retries from its
// outbox: a retry with the same key returns the same Notice, and the same
// key with another body gets 422 idempotency-key-reuse. 201.
func (h *Handlers) Notice(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	key := strings.ToLower(strings.TrimSpace(r.Header.Get("Idempotency-Key")))
	if key == "" {
		return web.Problem(web.MalformedRequest, "Idempotency-Key is required on this call.")
	}
	if !idemPattern.MatchString(key) {
		return web.Problem(web.MalformedRequest, "Idempotency-Key must be a UUID.")
	}
	var b noticeBody
	if _, err := web.ReadBody(r, &b, false, web.MediaJSON); err != nil {
		return err
	}
	var errs []web.FieldError
	if !catalogue.IsUUID(b.User) {
		errs = append(errs, web.FieldError{Pointer: "/user", Message: "A User id (UUID)."})
	}
	if b.Kind != "forum" {
		errs = append(errs, web.FieldError{Pointer: "/kind", Message: "Only forum."})
	}
	if b.Ref == "" || len(b.Ref) > 200 {
		errs = append(errs, web.FieldError{Pointer: "/ref", Message: "A reference of 1 to 200 characters."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var n noticeJSON
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM app_user WHERE id = $1`, b.User).Scan(&status)
		if db.NotFound(err) || status == string(identity.Erased) {
			return web.Problem(web.NotFound, "No such user.")
		}
		if err != nil {
			return err
		}
		var user, ref string
		var created time.Time
		var read *time.Time
		err = tx.QueryRow(ctx, `
			INSERT INTO notice (user_id, kind, text, ref, idempotency_key) VALUES ($1, 'forum', $2, $3, $4)
			ON CONFLICT (idempotency_key) DO NOTHING
			RETURNING id, user_id, ref, created_at, read_at`, b.User, forumText, b.Ref, key).
			Scan(&n.ID, &user, &ref, &created, &read)
		if err == nil {
			// The forum is a service, not a User, so the actor is null. A
			// replay writes nothing, so it is not audited again.
			err = audit.Write(ctx, tx, audit.Event{
				Action: "notice.create", ObjectType: "user", ObjectID: user,
				Detail: map[string]any{"notice": n.ID, "ref": ref, "service": "forum"},
			})
		} else if db.NotFound(err) {
			err = tx.QueryRow(ctx, `
				SELECT id, user_id, ref, created_at, read_at FROM notice WHERE idempotency_key = $1`, key).
				Scan(&n.ID, &user, &ref, &created, &read)
			if err == nil && (user != b.User || ref != b.Ref) {
				return web.Problem(web.IdempotencyKeyReuse, "This Idempotency-Key was used with a different request.")
			}
		}
		if err != nil {
			return err
		}
		n.Kind, n.Text, n.CreatedAt, n.ReadAt = "forum", forumText, ist.Of(created), ist.OfPtr(read)
		return nil
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, n)
}

// ---- GET /internal/gated-auth ----

// S3KeyHeader carries the object key on an allow.
const S3KeyHeader = "X-Commons-S3-Key"

// UserHeader names the User, from the content host's cookie or start
// token, which the proxy has already verified _(assumed)_.
const UserHeader = "X-Commons-User"

// GatedAuth is GET /internal/gated-auth?run=&rev=&path=, the content host's
// auth subrequest (api.md flow 3, step 3). It checks the User, the Run's
// state, the item's access and schedule, and answers 200 with the S3 key in
// a header, or a problem (401, 403, 404). The API never reads the bytes.
// Only the current revision is served _(assumed)_.
func (h *Handlers) GatedAuth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	userID := strings.ToLower(r.Header.Get(UserHeader))
	if !catalogue.IsUUID(userID) {
		return web.Problem(web.Unauthenticated, "No User for this request.")
	}
	u, err := identity.ByID(ctx, h.Pool, userID)
	if db.NotFound(err) || (err == nil && u.Status == identity.Erased) {
		return web.Problem(web.Unauthenticated, "No such user.")
	}
	if err != nil {
		return err
	}
	if u.Status == identity.Suspended || u.Status == identity.ErasurePending {
		return web.Problem(web.UserSuspended, "The account is suspended.")
	}
	rev, err := strconv.Atoi(q.Get("rev"))
	if err != nil || rev < 1 {
		return web.InvalidField("?rev", "A revision number.")
	}
	p := strings.TrimPrefix(q.Get("path"), "/")
	if p == "" || strings.Contains(p, "..") || strings.Contains(p, "\\") {
		return web.Problem(web.NotFound, "No such file.")
	}
	ru, err := catalogue.VisibleRun(ctx, h.Pool, u.ID, q.Get("run"), false)
	if err != nil {
		return err
	}
	if ru.CurrentRev == nil || *ru.CurrentRev != rev {
		return web.Problem(web.NotFound, "That revision is not served.")
	}
	rv, err := access.CurrentRevision(ctx, h.Pool, ru)
	if err != nil {
		return err
	}
	it := rv.FindByPath(p)
	c, err := access.CallerFor(ctx, h.Pool, u.ID, ru)
	if err != nil {
		return err
	}
	d := access.Decide(c, ru, it, time.Now())
	if pr := d.Problem(); pr != nil {
		return pr
	}
	w.Header().Set(S3KeyHeader, catalogue.RevisionPrefix(ru.ID, rev, rv.S3Prefix)+p)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	return nil
}
