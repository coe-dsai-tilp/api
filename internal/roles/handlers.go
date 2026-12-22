// Package roles serves role definitions and role grants
// (commons docs/api.md section 5.2).
package roles

import (
	"context"
<<<<<<< HEAD
	"errors"
	"net/http"
=======
	"encoding/json"
	"net/http"
	"net/url"
>>>>>>> 19b169b (24 bugs rectified)
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves /roles and /role-grants.
type Handlers struct {
	Pool  *pgxpool.Pool
	Pager *web.Pager
}

type roleJSON struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	CreatedAt   ist.Time `json:"created_at"`
	UpdatedAt   ist.Time `json:"updated_at"`
	updatedAt   time.Time
}

type scopeInput struct {
	Type string  `json:"type"`
	ID   *string `json:"id"`
}

type scopeJSON struct {
	Type  string  `json:"type"`
	ID    *string `json:"id"`
	Short *string `json:"short"`
}

type grantJSON struct {
	ID        string    `json:"id"`
	User      string    `json:"user"`
	Role      string    `json:"role"`
	Scope     scopeJSON `json:"scope"`
	ValidFrom ist.Time  `json:"valid_from"`
	ValidTo   ist.Time  `json:"valid_to"`
	Active    bool      `json:"active"`
	GrantedBy *string   `json:"granted_by"`
	createdAt time.Time
}

const grantSelect = `
	SELECT g.id, g.user_id, r.name, g.scope_type, g.scope_id::text,
	       CASE g.scope_type
	         WHEN 'run' THEN (SELECT c.code || '-' || ru.code FROM run ru JOIN course c ON c.id = ru.course_id WHERE ru.id = g.scope_id)
	         WHEN 'course' THEN (SELECT slug FROM course WHERE id = g.scope_id)
	       END,
	       g.valid_from, g.valid_to,
	       (g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to)),
	       g.granted_by::text, g.created_at
	  FROM role_grant g
	  JOIN role r ON r.id = g.role_id`

func scanGrant(row pgx.Row) (grantJSON, error) {
	var g grantJSON
	var from time.Time
	var to *time.Time
	err := row.Scan(&g.ID, &g.User, &g.Role, &g.Scope.Type, &g.Scope.ID, &g.Scope.Short,
		&from, &to, &g.Active, &g.GrantedBy, &g.createdAt)
	if err != nil {
		return g, err
	}
	g.ValidFrom = ist.Of(from)
	g.ValidTo = ist.OfPtr(to)
	return g, nil
}

// resolveScope resolves a scope (platform/org/course/run) where id may be a
// UUID or a short form (slug for course, ccc-rrr for run) and returns the
// canonical UUID, orgID, courseID, and authz chain.
func resolveScope(ctx context.Context, q db.Q, scopeType string, rawID *string) (scopeID, orgID, courseID string, chain []authz.Scope, err error) {
	switch scopeType {
	case "platform":
		if rawID != nil && *rawID != "" {
			return "", "", "", nil, web.InvalidField("/scope/id", "Must be null for platform scope.")
		}
		return "", "", "", []authz.Scope{authz.Platform}, nil
	case "org":
		if rawID == nil || !catalogue.IsUUID(*rawID) {
			return "", "", "", nil, web.Problem(web.NotFound, "No such org.")
		}
		var id string
		if err := q.QueryRow(ctx, `SELECT id FROM org WHERE id = $1`, *rawID).Scan(&id); err != nil {
			if db.NotFound(err) {
				return "", "", "", nil, web.Problem(web.NotFound, "No such org.")
			}
			return "", "", "", nil, err
		}
		return id, id, "", authz.OrgChain(id), nil
	case "course":
		if rawID == nil || *rawID == "" {
			return "", "", "", nil, web.InvalidField("/scope/id", "Required for course scope.")
		}
		var id, oID string
		if catalogue.IsUUID(*rawID) {
			err = q.QueryRow(ctx, `SELECT id, org_id FROM course WHERE id = $1`, *rawID).Scan(&id, &oID)
		} else {
			err = q.QueryRow(ctx, `SELECT id, org_id FROM course WHERE slug = $1`, *rawID).Scan(&id, &oID)
		}
		if db.NotFound(err) {
			return "", "", "", nil, web.Problem(web.NotFound, "No such course.")
		}
		if err != nil {
			return "", "", "", nil, err
		}
		return id, oID, id, authz.CourseChain(id, oID), nil
	case "run":
		if rawID == nil || *rawID == "" {
			return "", "", "", nil, web.InvalidField("/scope/id", "Required for run scope.")
		}
		var id, cID, oID string
		if catalogue.IsUUID(*rawID) {
			err = q.QueryRow(ctx, `SELECT id, course_id, org_id FROM run WHERE id = $1`, *rawID).Scan(&id, &cID, &oID)
		} else {
			err = q.QueryRow(ctx, `
				SELECT ru.id, ru.course_id, ru.org_id
				  FROM run ru JOIN course c ON c.id = ru.course_id
				 WHERE (c.code || '-' || ru.code) = $1`, *rawID).Scan(&id, &cID, &oID)
		}
		if db.NotFound(err) {
			return "", "", "", nil, web.Problem(web.NotFound, "No such run.")
		}
		if err != nil {
			return "", "", "", nil, err
		}
		return id, oID, cID, authz.RunChain(id, cID, oID), nil
	default:
		return "", "", "", nil, web.InvalidField("/scope/type", "Must be platform, org, course, or run.")
	}
}

type createGrantsReq struct {
	User      string     `json:"user"`
	Roles     []string   `json:"roles"`
	Scope     scopeInput `json:"scope"`
	ValidFrom *string    `json:"valid_from"`
	ValidTo   *string    `json:"valid_to"`
}

// CreateGrants is POST /role-grants (api.md section 5.2).
// One grant per role, all or nothing (403). Returns 201 with an array, no Location.
// A learner grant on a run creates or reactivates the Enrolment (flow 4).
func (h *Handlers) CreateGrants(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User

	var req createGrantsReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if !catalogue.IsUUID(req.User) {
		return web.InvalidField("/user", "Must be a valid user UUID.")
	}
	if len(req.Roles) == 0 {
		return web.InvalidField("/roles", "Provide at least one role.")
	}
	if slices.Contains(req.Roles, "learner") && req.Scope.Type != "run" {
		return web.InvalidField("/scope/type", "learner is granted at Run scope only.")
	}

	validFrom := time.Now()
	if req.ValidFrom != nil && *req.ValidFrom != "" {
		t, err := time.Parse(time.RFC3339, *req.ValidFrom)
		if err != nil {
			return web.InvalidField("/valid_from", "Use RFC 3339 timestamp.")
		}
		validFrom = t
	}
	var validTo *time.Time
	if req.ValidTo != nil && *req.ValidTo != "" {
		t, err := time.Parse(time.RFC3339, *req.ValidTo)
		if err != nil {
			return web.InvalidField("/valid_to", "Use RFC 3339 timestamp.")
		}
		if !t.After(validFrom) {
			return web.InvalidField("/valid_to", "Must be after valid_from.")
		}
		validTo = &t
	}

	scopeID, orgID, _, chain, err := resolveScope(ctx, h.Pool, req.Scope.Type, req.Scope.ID)
	if err != nil {
		return err
	}

	// api.md flow 4: learner is granted at Run scope only.
	if slices.Contains(req.Roles, "learner") && req.Scope.Type != "run" {
		return web.InvalidField("/scope/type", "learner is granted at Run scope only.")
	}

	// All or nothing permission check: role.grant:<role> at a containing scope.
	for _, roleName := range req.Roles {
		ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.grant:"+roleName, chain)
		if err != nil {
			return err
		}
		if !ok {
			return web.Problem(web.Forbidden, "Not allowed to grant role "+roleName+" at this scope.")
		}
	}

	var out []grantJSON
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var scopeParam *string
		if scopeID != "" {
			scopeParam = &scopeID
		}
		var runIDForAudit string
		if req.Scope.Type == "run" {
			runIDForAudit = scopeID
		}

		for _, roleName := range req.Roles {
			var roleID string
			if err := tx.QueryRow(ctx, `SELECT id FROM role WHERE name = $1`, roleName).Scan(&roleID); err != nil {
				if db.NotFound(err) {
					return web.InvalidField("/roles", "Unknown role: %s", roleName)
				}
				return err
			}
			if roleName == "learner" {
				var active bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM role_grant
						 WHERE user_id = $1 AND role_id = $2
						   AND scope_type = 'run' AND scope_id = $3
						   AND valid_from <= now() AND (valid_to IS NULL OR now() < valid_to)
					)`, req.User, roleID, scopeID).Scan(&active); err != nil {
					return err
				}
				if active {
					return web.Problem(web.AlreadyEnrolled, "The user is already enrolled in this run.")
				}
			}

			var grantID string
			if err := tx.QueryRow(ctx, `
				INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, valid_from, valid_to, granted_by)
				VALUES ($1, $2, $3, $4::uuid, $5, $6, $7)
				RETURNING id`, req.User, roleID, req.Scope.Type, scopeParam, validFrom, validTo, caller.ID,
			).Scan(&grantID); err != nil {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.ConstraintName == "role_grant_user_id_fkey" {
					return web.InvalidField("/user", "No such user.")
				}
				return err
			}

			// Flow 4: granting learner on a run creates or reactivates the Enrolment.
			if roleName == "learner" && req.Scope.Type == "run" {
				var currentRev *int
				if err := tx.QueryRow(ctx, `SELECT current_rev FROM run WHERE id = $1`, scopeID).Scan(&currentRev); err != nil {
					return err
				}
				var existingID, existingStatus string
				err := tx.QueryRow(ctx, `SELECT id, status FROM enrolment WHERE user_id = $1 AND run_id = $2 FOR UPDATE`, req.User, scopeID).Scan(&existingID, &existingStatus)
				if existingStatus == "enrolled" || existingStatus == "completed" {
					return web.Problem(web.AlreadyEnrolled, "The user is already enrolled in this run.")
				}
				if db.NotFound(err) {
					var eid string
					if err := tx.QueryRow(ctx, `
						INSERT INTO enrolment (user_id, run_id, joined_rev, status, source)
						VALUES ($1, $2, $3, 'enrolled', 'admin') RETURNING id`,
						req.User, scopeID, currentRev).Scan(&eid); err != nil {
						return err
					}
					if err := audit.Write(ctx, tx, audit.Event{
						Actor: caller.ID, Action: "enrolment.create", ObjectType: "enrolment", ObjectID: eid,
						OrgID: orgID, RunID: runIDForAudit, Detail: map[string]any{"source": "admin"},
					}); err != nil {
						return err
					}
				} else if err == nil {
					if _, err := tx.Exec(ctx, `
						UPDATE enrolment SET status = 'enrolled', enrolled_at = now(), joined_rev = $2, source = 'admin'
						 WHERE id = $1`, existingID, currentRev); err != nil {
						return err
					}
					if err := audit.Write(ctx, tx, audit.Event{
						Actor: caller.ID, Action: "enrolment.reactivate", ObjectType: "enrolment", ObjectID: existingID,
						OrgID: orgID, RunID: runIDForAudit, Detail: map[string]any{"source": "admin"},
					}); err != nil {
						return err
					}
				} else {
					return err
				}
			}

			if err := audit.Write(ctx, tx, audit.Event{
				Actor: caller.ID, Action: "role.grant", ObjectType: "role_grant", ObjectID: grantID,
				OrgID: orgID, RunID: runIDForAudit,
				Detail: map[string]any{"role": roleName, "scope_type": req.Scope.Type, "user": req.User},
			}); err != nil {
				return err
			}

			g, err := scanGrant(tx.QueryRow(ctx, grantSelect+` WHERE g.id = $1`, grantID))
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return nil
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, out)
}

// ListGrants is GET /role-grants (api.md section 5.2).
// Requires role.read at the scope. Query subset: user, role, scope_type, scope_id, active.
func (h *Handlers) ListGrants(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var active *bool
	if s := q.Get("active"); s != "" {
		b, err := strconv.ParseBool(s)
		if err != nil {
			return web.InvalidField("?active", "Must be true or false.")
		}
		active = &b
	}
	var scopeID *string
	if s := q.Get("scope_id"); s != "" {
		scopeID = &s
	}
	return h.queryGrants(w, r, grantFilter{
		User:      q.Get("user"),
		Role:      q.Get("role"),
		ScopeType: q.Get("scope_type"),
		ScopeID:   scopeID,
		Active:    active,
	}, "GET /role-grants")
}

type grantFilter struct {
<<<<<<< HEAD
	User      string
	Role      string
	ScopeType string
	ScopeID   *string
	Active    *bool
=======
	User      string  `json:"user"`
	Role      string  `json:"role"`
	ScopeType string  `json:"scope_type"`
	ScopeID   *string `json:"scope_id"`
	Active    *bool   `json:"active"`
	ValidFrom *string `json:"valid_from"`
	ValidTo   *string `json:"valid_to"`
	Sort      string  `json:"-"`
}

// SearchGrants is POST /role-grants/search (api.md section 5.2).
func (h *Handlers) SearchGrants(w http.ResponseWriter, r *http.Request) error {
	var body web.SearchBody
	if _, err := web.ReadBody(r, &body, true, web.MediaJSON); err != nil {
		return err
	}
	filter, err := json.Marshal(body.Filter)
	if err != nil {
		return err
	}
	var f grantFilter
	if err := json.Unmarshal(filter, &f); err != nil {
		return web.InvalidField("/filter", "Must be an object.")
	}
	for field := range body.Filter {
		if !slices.Contains([]string{"user", "role", "scope_type", "scope_id", "active", "valid_from", "valid_to"}, field) {
			return web.InvalidField("/filter/"+field, "Not a filter field of this search.")
		}
	}
	if len(body.Sort) > 1 || (len(body.Sort) == 1 && !slices.Contains([]string{"-valid_from", "valid_from", "-created_at", "created_at"}, body.Sort[0])) {
		return web.InvalidField("/sort", "Sort by valid_from or created_at.")
	}
	f.Sort = "-valid_from"
	if len(body.Sort) == 1 {
		f.Sort = body.Sort[0]
	}
	q := r.URL.Query()
	if body.Limit != nil {
		q.Set("limit", strconv.Itoa(*body.Limit))
	}
	if body.Cursor != nil {
		q.Set("cursor", *body.Cursor)
	}
	r2 := r.Clone(r.Context())
	r2.URL = &url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
	bind, _ := json.Marshal(body)
	return h.queryGrants(w, r2, f, "POST /role-grants/search|"+string(bind))
>>>>>>> 19b169b (24 bugs rectified)
}

func (h *Handlers) queryGrants(w http.ResponseWriter, r *http.Request, f grantFilter, bindPrefix string) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User

	var chain []authz.Scope
	var resolvedScopeID string
	if f.ScopeID != nil && f.ScopeType == "" {
		return web.InvalidField("?scope_type", "Give scope_type with scope_id.")
	}
	if f.ScopeType != "" && !slices.Contains([]string{"platform", "org", "course", "run"}, f.ScopeType) {
		return web.InvalidField("?scope_type", "Must be platform, org, course, or run.")
	}
	if f.ScopeType != "" && f.ScopeID != nil {
		var err error
		resolvedScopeID, _, _, chain, err = resolveScope(ctx, h.Pool, f.ScopeType, f.ScopeID)
		if err != nil {
			return err
		}
	} else {
		chain = []authz.Scope{authz.Platform}
	}

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.read", chain)
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to read role grants at this scope.")
	}

	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, bindPrefix+"|"+caller.ID+"|"+f.ScopeType+"|"+resolvedScopeID, max)
	if err != nil {
		return err
	}

	conds := []string{"1=1"}
	args := []any{}
	add := func(sql string, v any) {
		args = append(args, v)
		conds = append(conds, strings.Replace(sql, "?", "$"+strconv.Itoa(len(args)), 1))
	}
	if f.User != "" {
		if !catalogue.IsUUID(f.User) {
			return web.InvalidField("/user", "Must be a valid UUID.")
		}
		add("g.user_id = ?", f.User)
	}
	if f.Role != "" {
		add("r.name = ?", f.Role)
	}
	if f.ScopeType != "" {
		add("g.scope_type = ?", f.ScopeType)
	}
	if resolvedScopeID != "" {
		add("g.scope_id = ?::uuid", resolvedScopeID)
	}
	if f.Active != nil {
		if *f.Active {
			conds = append(conds, "(g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to))")
		} else {
			conds = append(conds, "NOT (g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to))")
		}
	}
<<<<<<< HEAD
=======
	if f.ValidFrom != nil && *f.ValidFrom != "" {
		t, err := time.Parse(time.RFC3339, *f.ValidFrom)
		if err != nil {
			return web.InvalidField("/valid_from", "Use RFC 3339 timestamp.")
		}
		add("g.valid_from >= ?", t)
	}
	if f.ValidTo != nil && *f.ValidTo != "" {
		t, err := time.Parse(time.RFC3339, *f.ValidTo)
		if err != nil {
			return web.InvalidField("/valid_to", "Use RFC 3339 timestamp.")
		}
		add("g.valid_to <= ?", t)
	}
	sortExpr, desc := "g.valid_from", true
	if f.Sort == "created_at" || f.Sort == "-created_at" {
		sortExpr, desc = "g.created_at", strings.HasPrefix(f.Sort, "-")
	} else if f.Sort == "valid_from" {
		desc = false
	}
>>>>>>> 19b169b (24 bugs rectified)
	if len(pg.After) == 2 {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		cmp := ">"
		if desc {
			cmp = "<"
		}
		conds = append(conds, "("+sortExpr+", g.id::text) "+cmp+" ($"+strconv.Itoa(len(args)-1)+"::timestamptz, $"+strconv.Itoa(len(args))+"::text)")
	}

	args = append(args, pg.Limit+1)
	orderDir := "ASC"
	if desc {
		orderDir = "DESC"
	}
	sql := grantSelect + " WHERE " + strings.Join(conds, " AND ") +
		" ORDER BY " + sortExpr + " " + orderDir + ", g.id::text " + orderDir + " LIMIT $" + strconv.Itoa(len(args))

	rows, err := h.Pool.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	items := []grantJSON{}
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return err
		}
		items = append(items, g)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, items, func(g grantJSON) []string {
		if sortExpr == "g.created_at" {
			return []string{g.createdAt.UTC().Format(time.RFC3339Nano), g.ID}
		}
		return []string{g.ValidFrom.Time.UTC().Format(time.RFC3339Nano), g.ID}
	}))
}

// GetGrant is GET /role-grants/{id} (api.md section 5.2).
// Requires role.read at a containing scope, or the grant's own User.
func (h *Handlers) GetGrant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such role grant.")
	}

	g, err := scanGrant(h.Pool.QueryRow(ctx, grantSelect+` WHERE g.id = $1`, id))
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such role grant.")
	}
	if err != nil {
		return err
	}

	if g.User != caller.ID {
		_, _, _, chain, err := resolveScope(ctx, h.Pool, g.Scope.Type, g.Scope.ID)
		if err != nil {
			return web.Problem(web.NotFound, "No such role grant.")
		}
		ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.read", chain)
		if err != nil {
			return err
		}
		if !ok {
			return web.Problem(web.NotFound, "No such role grant.")
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, g)
}

type endGrantReq struct {
	Reason string `json:"reason"`
}

// EndGrant is POST /role-grants/{id}/end (api.md section 5.2).
// Requires role.grant:<role> at a containing scope. Sets valid_to; never deleted.
func (h *Handlers) EndGrant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such role grant.")
	}

	var req endGrantReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return web.InvalidField("/reason", "Required.")
	}

	var out grantJSON
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		g, err := scanGrant(tx.QueryRow(ctx, grantSelect+` WHERE g.id = $1`, id))
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such role grant.")
		}
		if err != nil {
			return err
		}

		scopeID, orgID, _, chain, err := resolveScope(ctx, tx, g.Scope.Type, g.Scope.ID)
		if err != nil {
			return err
		}
		ok, err := authz.Allowed(ctx, tx, caller.ID, "role.grant:"+g.Role, chain)
		if err != nil {
			return err
		}
		if !ok {
			return web.Problem(web.NotFound, "No such role grant.")
		}

<<<<<<< HEAD
		var ended bool
		if err := tx.QueryRow(ctx, `SELECT coalesce(valid_to <= now(), false) FROM role_grant WHERE id = $1 FOR UPDATE`, id).Scan(&ended); err != nil {
			return err
		}
		if ended {
			return web.Problem(web.InvalidTransition, "This grant has already ended.")
=======
		// Choice: ending an ended grant gives 409 (approved).
		if !g.ValidTo.IsZero() {
			return web.Problem(web.InvalidTransition, "Role grant already ended.")
>>>>>>> 19b169b (24 bugs rectified)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE role_grant SET valid_to = greatest(now(), valid_from)
			 WHERE id = $1`, id); err != nil {
			return err
		}

		var runIDForAudit string
		if g.Scope.Type == "run" {
			runIDForAudit = scopeID
		}

		// Flow 4: ending a learner grant withdraws the active enrolment.
		if g.Role == "learner" && g.Scope.Type == "run" {
			var eid, status string
			err := tx.QueryRow(ctx, `SELECT id, status FROM enrolment WHERE user_id = $1 AND run_id = $2 FOR UPDATE`,
				g.User, scopeID).Scan(&eid, &status)
			if err == nil && (status == "enrolled" || status == "completed") {
				if _, err := tx.Exec(ctx, `UPDATE enrolment SET status = 'removed' WHERE id = $1`, eid); err != nil {
					return err
				}
				if err := audit.Write(ctx, tx, audit.Event{
					Actor: caller.ID, Action: "enrolment.remove", ObjectType: "enrolment", ObjectID: eid,
					OrgID: orgID, RunID: runIDForAudit, Detail: map[string]any{"from": status, "reason": reason},
				}); err != nil {
					return err
				}
			}
		}

		if err := audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "role.revoke", ObjectType: "role_grant", ObjectID: id,
			OrgID: orgID, RunID: runIDForAudit, Detail: map[string]any{"role": g.Role, "reason": reason},
		}); err != nil {
			return err
		}

		out, err = scanGrant(tx.QueryRow(ctx, grantSelect+` WHERE g.id = $1`, id))
		return err
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, out)
}

func scanRole(row pgx.Row) (roleJSON, error) {
	var rl roleJSON
	var created time.Time
	err := row.Scan(&rl.ID, &rl.Name, &rl.Permissions, &created, &rl.updatedAt)
	if err == nil {
		rl.CreatedAt = ist.Of(created)
		rl.UpdatedAt = ist.Of(rl.updatedAt)
		if rl.Permissions == nil {
			rl.Permissions = []string{}
		}
	}
	return rl, err
}

// ListRoles is GET /roles (api.md section 5.2). Not paged.
func (h *Handlers) ListRoles(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, name, permissions, created_at, updated_at
		  FROM role ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()

	items := []roleJSON{}
	for rows.Next() {
		rl, err := scanRole(rows)
		if err != nil {
			return err
		}
		items = append(items, rl)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// GetRole is GET /roles/{name} (api.md section 5.2).
func (h *Handlers) GetRole(w http.ResponseWriter, r *http.Request) error {
	rl, err := scanRole(h.Pool.QueryRow(r.Context(), `
		SELECT id, name, permissions, created_at, updated_at
		  FROM role WHERE name = $1`, r.PathValue("name")))
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such role.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(rl.ID, rl.updatedAt))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, rl)
}

type roleReq struct {
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
}

var roleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

<<<<<<< HEAD
// knownPermissions are those of the Role table in data-model.md, without
// role.grant:<role>.
=======
>>>>>>> 19b169b (24 bugs rectified)
var knownPermissions = strings.Fields(`
	content.read content.read_enrolled preview.read attempt.create post.create post.read
	certificate.read_own run.create run.write repo.read revision.append qb.write run.submit
	run.approve run.reject run.takedown run.restore course.create course.update org.update
	role.read role.update user.read user.suspend user.correct_identity setting.update audit.read
	consent.read erasure.process incident.manage query.unbounded post.moderate report.handle
	grievance.handle infraction.record note.create note.read`)

<<<<<<< HEAD
// checkPermissions refuses unknown permission strings (api.md section 5.2).
func checkPermissions(ctx context.Context, q db.Q, perms []string, self string) error {
	for _, p := range perms {
		ok := slices.Contains(knownPermissions, p)
		if role, is := strings.CutPrefix(p, "role.grant:"); is {
			ok = role == self
			if !ok {
				if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role WHERE name = $1)`, role).Scan(&ok); err != nil {
=======
func checkPermissions(ctx context.Context, q db.Q, perms []string, self string) error {
	for _, permission := range perms {
		known := slices.Contains(knownPermissions, permission)
		if role, isGrant := strings.CutPrefix(permission, "role.grant:"); isGrant {
			known = role == self
			if !known {
				if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role WHERE name = $1)`, role).Scan(&known); err != nil {
>>>>>>> 19b169b (24 bugs rectified)
					return err
				}
			}
		}
<<<<<<< HEAD
		if !ok {
			return web.InvalidField("/permissions", "Unknown permission: %s", p)
=======
		if !known {
			return web.InvalidField("/permissions", "Unknown permission: %s", permission)
>>>>>>> 19b169b (24 bugs rectified)
		}
	}
	return nil
}

// CreateRole is POST /roles (api.md section 5.2). Requires role.update (platform).
func (h *Handlers) CreateRole(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.update", []authz.Scope{authz.Platform})
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to create roles.")
	}

	var req roleReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	name := strings.TrimSpace(req.Name)
	if !roleNamePattern.MatchString(name) {
		return web.InvalidField("/name", "A lowercase letter, then letters, digits or underscores.")
	}
	if req.Permissions == nil {
		req.Permissions = []string{}
	}
	slices.Sort(req.Permissions)
	req.Permissions = slices.Compact(req.Permissions)
	if err := checkPermissions(ctx, h.Pool, req.Permissions, name); err != nil {
		return err
	}

	var rl roleJSON
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role WHERE name = $1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return web.InvalidField("/name", "A role with this name already exists.")
		}
		var err error
		rl, err = scanRole(tx.QueryRow(ctx, `
			INSERT INTO role (name, permissions) VALUES ($1, $2)
			RETURNING id, name, permissions, created_at, updated_at`, name, req.Permissions))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "role.create", ObjectType: "role", ObjectID: rl.ID,
			Detail: map[string]any{"name": rl.Name, "permissions": rl.Permissions},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("ETag", web.ETag(rl.ID, rl.updatedAt))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, rl)
}

// PutRole is PUT /roles/{name} (api.md section 5.2).
// Requires role.update (platform) and If-Match. Replaces the permission list.
func (h *Handlers) PutRole(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	name := r.PathValue("name")

	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.update", []authz.Scope{authz.Platform})
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to update roles.")
	}

	var req struct {
		Permissions []string `json:"permissions"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.Permissions == nil {
		req.Permissions = []string{}
	}
	slices.Sort(req.Permissions)
	req.Permissions = slices.Compact(req.Permissions)
	if err := checkPermissions(ctx, h.Pool, req.Permissions, name); err != nil {
		return err
	}

	var rl roleJSON
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := scanRole(tx.QueryRow(ctx, `
			SELECT id, name, permissions, created_at, updated_at
			  FROM role WHERE name = $1 FOR UPDATE`, name))
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such role.")
		}
		if err != nil {
			return err
		}
		if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.updatedAt)); err != nil {
			return err
		}
		rl, err = scanRole(tx.QueryRow(ctx, `
			UPDATE role SET permissions = $2 WHERE id = $1
			RETURNING id, name, permissions, created_at, updated_at`, cur.ID, req.Permissions))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor: caller.ID, Action: "role.update", ObjectType: "role", ObjectID: rl.ID,
			Detail: map[string]any{"name": rl.Name, "old": cur.Permissions, "new": rl.Permissions},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("ETag", web.ETag(rl.ID, rl.updatedAt))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, rl)
}
