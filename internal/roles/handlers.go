// Package roles serves role definitions and role grants
// (commons docs/api.md section 5.2).
package roles

import (
	"context"
	"errors"
	"net/http"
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
	"github.com/coe-dsai-tilp/api/internal/jobs"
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

// roleHeld is the refusal of a grant that overlaps one the User already has.
func roleHeld(role string) error {
	return web.Problem(web.RoleAlreadyHeld, "The user already holds the role "+role+" at this scope for some of this time.").With("role", role)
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
	for i, roleName := range req.Roles {
		if slices.Contains(req.Roles[:i], roleName) {
			return web.InvalidField("/roles", "%s is listed twice.", roleName)
		}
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

		// One request at a time gives roles to this User. So the check for a
		// grant that is already there sees what another request has just made.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('role-grant:' || $1, 0))`, req.User); err != nil {
			return err
		}

		for _, roleName := range req.Roles {
			var grantID string
			if roleName == "learner" {
				// Flow 4: a learner grant on a run creates or reactivates the
				// Enrolment. Core's grant_run_learner does both, checks
				// role.grant:learner and an active Enrolment, and writes the
				// AuditEvents.
				err := tx.QueryRow(ctx, `
					SELECT grant_id FROM grant_run_learner($1, $2, $3, $4, nullif($5, '')::inet, nullif($6, ''))`,
					req.User, scopeID, validFrom, validTo, web.ClientIP(ctx), web.RequestID(ctx)).Scan(&grantID)
				if msg, _, ok := db.Raised(err); ok {
					switch msg {
					case "already-enrolled":
						return web.Problem(web.AlreadyEnrolled, "The user is already enrolled in this run.")
					case "user-not-ready":
						return web.InvalidField("/user", "No such user, or the user is suspended or has not finished on-boarding.")
					}
				}
				if err != nil {
					return err
				}
			} else {
				var roleID string
				if err := tx.QueryRow(ctx, `SELECT id FROM role WHERE name = $1`, roleName).Scan(&roleID); err != nil {
					if db.NotFound(err) {
						return web.InvalidField("/roles", "Unknown role: %s", roleName)
					}
					return err
				}
				// Two grants in force together would leave the role in place when
				// one of them is ended. One that has ended is history, and one that
				// starts when the other ends is a renewal: both are fine.
				var held bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM role_grant
						 WHERE user_id = $1 AND role_id = $2 AND scope_type = $3
						   AND scope_id IS NOT DISTINCT FROM $4::uuid
						   AND (valid_to IS NULL OR (valid_to > valid_from AND valid_to > greatest(now(), $5::timestamptz)))
						   AND ($6::timestamptz IS NULL OR valid_from < $6))`,
					req.User, roleID, req.Scope.Type, scopeParam, validFrom, validTo).Scan(&held); err != nil {
					return err
				}
				if held {
					return roleHeld(roleName)
				}
				if err := tx.QueryRow(ctx, `
					INSERT INTO role_grant (user_id, role_id, scope_type, scope_id, valid_from, valid_to, granted_by)
					VALUES ($1, $2, $3, $4::uuid, $5, $6, $7)
					RETURNING id`, req.User, roleID, req.Scope.Type, scopeParam, validFrom, validTo, caller.ID,
				).Scan(&grantID); err != nil {
					var pe *pgconn.PgError
					if errors.As(err, &pe) && pe.ConstraintName == "role_grant_user_id_fkey" {
						return web.InvalidField("/user", "No such user.")
					}
					// rbac's rule, for a grant the check above could not see.
					if errors.As(err, &pe) && pe.ConstraintName == "role_grant_open_uniq" {
						return roleHeld(roleName)
					}
					return err
				}
				if err := audit.Write(ctx, tx, audit.Event{
					Actor: caller.ID, Action: "role.grant", ObjectType: "role_grant", ObjectID: grantID,
					OrgID: orgID, RunID: runIDForAudit,
					Detail: map[string]any{"role": roleName, "scope_type": req.Scope.Type, "user": req.User},
				}); err != nil {
					return err
				}
			}

			if err := jobs.SyncRepoGrant(ctx, tx, caller.ID, req.User, roleName, req.Scope.Type, scopeID); err != nil {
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
	User      string
	Role      string
	ScopeType string
	ScopeID   *string
	Active    *bool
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
	if len(pg.After) == 2 {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		conds = append(conds, "(g.created_at, g.id::text) < ($"+strconv.Itoa(len(args)-1)+", $"+strconv.Itoa(len(args))+")")
	}

	args = append(args, pg.Limit+1)
	sql := grantSelect + " WHERE " + strings.Join(conds, " AND ") +
		" ORDER BY g.created_at DESC, g.id::text DESC LIMIT $" + strconv.Itoa(len(args))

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
		return []string{g.createdAt.UTC().Format(time.RFC3339Nano), g.ID}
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

		if g.Role == "learner" && g.Scope.Type == "run" {
			// Flow 4: ending a learner grant removes the active Enrolment.
			// Core's end_run_learner does both and writes the AuditEvents.
			_, err := tx.Exec(ctx, `SELECT end_run_learner($1, $2, nullif($3, '')::inet, nullif($4, ''))`,
				id, reason, web.ClientIP(ctx), web.RequestID(ctx))
			if msg, _, ok := db.Raised(err); ok && msg == "invalid-transition" {
				return web.Problem(web.InvalidTransition, "This grant has already ended.")
			}
			if err != nil {
				return err
			}
		} else {
			var ended bool
			if err := tx.QueryRow(ctx, `SELECT coalesce(valid_to <= now(), false) FROM role_grant WHERE id = $1 FOR UPDATE`, id).Scan(&ended); err != nil {
				return err
			}
			if ended {
				return web.Problem(web.InvalidTransition, "This grant has already ended.")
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
			if err := audit.Write(ctx, tx, audit.Event{
				Actor: caller.ID, Action: "role.revoke", ObjectType: "role_grant", ObjectID: id,
				OrgID: orgID, RunID: runIDForAudit, Detail: map[string]any{"role": g.Role, "reason": reason},
			}); err != nil {
				return err
			}
		}
		if err := jobs.SyncRepoGrant(ctx, tx, caller.ID, g.User, g.Role, g.Scope.Type, scopeID); err != nil {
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

// knownPermissions are those of the Role table in data-model.md, without
// role.grant:<role>.
var knownPermissions = strings.Fields(`
	content.read content.read_enrolled preview.read attempt.create post.create post.read
	certificate.read_own run.create run.write repo.read revision.append qb.write run.submit
	run.approve run.reject run.takedown run.restore course.create course.update org.update
	role.read role.update user.read user.suspend user.correct_identity setting.update audit.read
	consent.read erasure.process incident.manage query.unbounded post.moderate report.handle
	grievance.handle infraction.record note.create note.read`)

// checkPermissions refuses unknown permission strings (api.md section 5.2).
func checkPermissions(ctx context.Context, q db.Q, perms []string, self string) error {
	for _, p := range perms {
		ok := slices.Contains(knownPermissions, p)
		if role, is := strings.CutPrefix(p, "role.grant:"); is {
			ok = role == self
			if !ok {
				if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role WHERE name = $1)`, role).Scan(&ok); err != nil {
					return err
				}
			}
		}
		if !ok {
			return web.InvalidField("/permissions", "Unknown permission: %s", p)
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

	// Without role.update here no one could edit a role again _(assumed)_.
	if name == "platform_admin" && !slices.Contains(req.Permissions, "role.update") {
		return web.InvalidField("/permissions", "platform_admin must keep role.update.")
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
