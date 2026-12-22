package users

import (
	"context"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/reauth"
	"github.com/coe-dsai-tilp/api/internal/service"
	"github.com/coe-dsai-tilp/api/internal/web"
)

func canPlatform(ctx context.Context, q db.Q, userID, perm string) (bool, error) {
	return authz.Allowed(ctx, q, userID, perm, []authz.Scope{authz.Platform})
}

// orgMemberRead is true when $2 holds user.read at an Org, or at platform,
// over u.id as a member of that Org. Membership is an active grant at the Org,
// or at one of its Courses or Runs (data-model.md names Org and Run; Courses
// and "active" were decided on 2026-12-23).
const orgMemberRead = `EXISTS (
	SELECT 1 FROM role_grant m
	  LEFT JOIN run mr ON m.scope_type = 'run' AND mr.id = m.scope_id
	  LEFT JOIN course mc ON mc.id = CASE m.scope_type WHEN 'course' THEN m.scope_id ELSE mr.course_id END
	 WHERE m.user_id = u.id
	   AND m.scope_type IN ('org', 'course', 'run')
	   AND m.valid_from <= now()
	   AND (m.valid_to IS NULL OR now() < m.valid_to)
	   AND access_check($2, 'user.read', ARRAY['org', 'platform'],
	     ARRAY[CASE m.scope_type WHEN 'org' THEN m.scope_id ELSE mc.org_id END, NULL]::uuid[]))`

// canReadUser reports user.read over the User.
func canReadUser(ctx context.Context, q db.Q, callerID, userID string) (bool, error) {
	ok, err := canPlatform(ctx, q, callerID, "user.read")
	if err != nil || ok {
		return ok, err
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user u WHERE u.id = $1 AND `+orgMemberRead+`)`,
		userID, callerID).Scan(&ok)
	return ok, err
}

func hasAnyRoleGrantPerm(ctx context.Context, q db.Q, userID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			  FROM role_grant g
			  JOIN role r ON r.id = g.role_id
			 CROSS JOIN LATERAL jsonb_array_elements_text(r.permissions) AS p(name)
			 WHERE g.user_id = $1
			   AND g.valid_from <= now()
			   AND (g.valid_to IS NULL OR now() < g.valid_to)
			   AND (p.name = 'user.read' OR p.name LIKE 'role.grant:%')
		)`, userID).Scan(&ok)
	return ok, err
}

// holdsOrgUserRead reports user.read through an active Org grant, at any Org.
func holdsOrgUserRead(ctx context.Context, q db.Q, userID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM role_grant g
			  JOIN role r ON r.id = g.role_id
			 WHERE g.user_id = $1
			   AND g.scope_type = 'org'
			   AND g.valid_from <= now()
			   AND (g.valid_to IS NULL OR now() < g.valid_to)
			   AND r.permissions ? 'user.read')`, userID).Scan(&ok)
	return ok, err
}

// erasedUser is the answer to anyone who addresses an erased User: 410 to a
// holder of user.read at an Org (api.md section 2, org_admin), 404 to the rest
// _(assumed: the permission stands for the role)_. No personal data is sent,
// so no user.read is audited.
func (h *Handlers) erasedUser(ctx context.Context, callerID, userID string) error {
	var erased bool
	if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user WHERE id = $1 AND status = 'erased')`,
		userID).Scan(&erased); err != nil || !erased {
		return err
	}
	ok, err := holdsOrgUserRead(ctx, h.Pool, callerID)
	if err != nil {
		return err
	}
	if ok {
		return web.Problem(web.UserErased, "This user was erased.")
	}
	return web.Problem(web.NotFound, "No such user.")
}

// GetUser is GET /users/{id} (api.md section 5.1). Requires user.read over the
// User. Audited.
func (h *Handlers) GetUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such user.")
	}
	if err := h.erasedUser(ctx, caller.User.ID, id); err != nil {
		return err
	}
	ok, err := canReadUser(ctx, h.Pool, caller.User.ID, id)
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.NotFound, "No such user.")
	}

	var u *identity.User
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var err error
		u, err = identity.ByID(ctx, tx, id)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such user.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     "user.read",
			ObjectType: "user",
			ObjectID:   u.ID,
		})
	})
	if err != nil {
		return err
	}
	return h.writeOtherUser(w, r, u)
}

type searchUsersReq struct {
	Email string `json:"email"`
}

// SearchUsers is POST /users/search (api.md section 5.1).
// Requires user.read or a role.grant:<role>. Body {email}, exact match, case ignored.
func (h *Handlers) SearchUsers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	ok, err := hasAnyRoleGrantPerm(ctx, h.Pool, caller.User.ID)
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to search users.")
	}

	var req searchUsersReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	email := strings.TrimSpace(req.Email)
	if email == "" {
		return web.Invalid(web.FieldError{Pointer: "/email", Message: "Required."})
	}

	var id string
	var name *string
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id, legal_name
			  FROM app_user
			 WHERE lower(email) = lower($1)
			   AND status <> 'erased'`, email).Scan(&id, &name)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such user.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     "user.read",
			ObjectType: "user",
			ObjectID:   id,
			Detail:     map[string]any{"via": "search"},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"id":   id,
		"name": name,
	})
}

type lookupUsersReq struct {
	IDs []string `json:"ids"`
}

type lookupUserItem struct {
	ID          string  `json:"id"`
	DisplayName string  `json:"display_name"`
	Name        *string `json:"name,omitempty"`
}

// readLookupIDs reads the body of POST /users/lookup: 1 to 100 UUIDs, returned
// without repeats.
func readLookupIDs(r *http.Request) ([]string, error) {
	var req lookupUsersReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return nil, err
	}
	if len(req.IDs) < 1 || len(req.IDs) > 100 {
		return nil, web.Invalid(web.FieldError{Pointer: "/ids", Message: "Provide between 1 and 100 user IDs."})
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.IDs))
	for _, raw := range req.IDs {
		if !catalogue.IsUUID(raw) {
			return nil, web.Invalid(web.FieldError{Pointer: "/ids", Message: "Each ID must be a valid UUID."})
		}
		if !seen[raw] {
			seen[raw] = true
			ids = append(ids, raw)
		}
	}
	return ids, nil
}

// LookupNames is POST /users/lookup with the forum's service token
// (api-internal.md section 4): display_name for every known id, never name.
// One user.read AuditEvent per call, with a null actor.
func (h *Handlers) LookupNames(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ids, err := readLookupIDs(r)
	if err != nil {
		return err
	}
	items := []lookupUserItem{}
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, display_name FROM app_user WHERE id = ANY($1::uuid[])`, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		returned := []string{}
		for rows.Next() {
			var it lookupUserItem
			if err := rows.Scan(&it.ID, &it.DisplayName); err != nil {
				return err
			}
			items = append(items, it)
			returned = append(returned, it.ID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Action: "user.read",
			Detail: map[string]any{"ids": returned, "via": "lookup", "service": service.Name(ctx)},
		})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// LookupUsers is POST /users/lookup (api.md section 5.1).
// Body {ids}, 1 to 100 distinct UUIDs. Returns only users the caller may see.
// display_name always; name only with user.read over that User. One user.read
// AuditEvent per call.
func (h *Handlers) LookupUsers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	ids, err := readLookupIDs(r)
	if err != nil {
		return err
	}

	hasUserRead, err := canPlatform(ctx, h.Pool, caller.User.ID, "user.read")
	if err != nil {
		return err
	}

	items := []lookupUserItem{}
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var rows pgx.Rows
		var err error
		if hasUserRead {
			rows, err = tx.Query(ctx, `
				SELECT id, display_name, legal_name
				  FROM app_user
				 WHERE id = ANY($1::uuid[])`, ids)
		} else {
			// Seen with user.read at an Org of theirs, or through "a grant that
			// names them": the caller's own, or one at a scope where the caller
			// holds role.read. Only the first gives the legal name.
			rows, err = tx.Query(ctx, `
				SELECT u.id, u.display_name, CASE WHEN m.read THEN u.legal_name END
				  FROM app_user u
				 CROSS JOIN LATERAL (SELECT `+orgMemberRead+` AS read) m
				 WHERE u.id = ANY($1::uuid[])
				   AND (m.read OR u.id = $2 OR EXISTS (
				     SELECT 1 FROM role_grant g
				       LEFT JOIN run ru ON g.scope_type = 'run' AND ru.id = g.scope_id
				       LEFT JOIN course c ON c.id = CASE g.scope_type WHEN 'course' THEN g.scope_id ELSE ru.course_id END
				      WHERE g.user_id = u.id
				        AND access_check($2, 'role.read', ARRAY['run', 'course', 'org', 'platform'],
				          ARRAY[ru.id, c.id, CASE g.scope_type WHEN 'org' THEN g.scope_id ELSE c.org_id END, NULL]::uuid[])))`,
				ids, caller.User.ID)
		}
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var it lookupUserItem
			if err := rows.Scan(&it.ID, &it.DisplayName, &it.Name); err != nil {
				return err
			}
			items = append(items, it)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		returned := make([]string, len(items))
		for i, it := range items {
			returned[i] = it.ID
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:  caller.User.ID,
			Action: "user.read",
			Detail: map[string]any{"ids": returned, "via": "lookup"},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

type reasonReq struct {
	Reason string `json:"reason"`
}

func (h *Handlers) setUserStatus(w http.ResponseWriter, r *http.Request, fromStatus, toStatus, action string) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such user.")
	}
	ok, err := canPlatform(ctx, h.Pool, caller.User.ID, "user.suspend")
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.NotFound, "No such user.")
	}

	var req reasonReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return web.Invalid(web.FieldError{Pointer: "/reason", Message: "Required."})
	}

	var u *identity.User
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := identity.ForUpdate(ctx, tx, id)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such user.")
		}
		if err != nil {
			return err
		}
		if cur.Status != fromStatus {
			return web.Problem(web.InvalidTransition, "Cannot change status from "+cur.Status+" to "+toStatus+".")
		}
		u, err = scanUpdated(ctx, tx, tx.QueryRow(ctx, `
			UPDATE app_user
			   SET status = $2
			 WHERE id = $1
			RETURNING id`, cur.ID, toStatus))
		if err != nil {
			return err
		}
		text := "Your account was suspended."
		if toStatus == identity.Active {
			text = "Your account is active again."
		}
		if _, err := tx.Exec(ctx, `INSERT INTO notice (user_id, kind, text) VALUES ($1, 'account', $2)`, u.ID, text); err != nil {
			return err
		}
		if err := jobs.SyncRepoUser(ctx, tx, caller.User.ID, u.ID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     action,
			ObjectType: "user",
			ObjectID:   u.ID,
			Detail:     map[string]any{"reason": reason, "from": fromStatus, "to": toStatus},
		})
	})
	if err != nil {
		return err
	}
	return h.writeOtherUser(w, r, u)
}

// SuspendUser is POST /users/{id}/suspend (api.md section 5.1).
func (h *Handlers) SuspendUser(w http.ResponseWriter, r *http.Request) error {
	return h.setUserStatus(w, r, identity.Active, identity.Suspended, "user.suspend")
}

// UnsuspendUser is POST /users/{id}/unsuspend (api.md section 5.1).
func (h *Handlers) UnsuspendUser(w http.ResponseWriter, r *http.Request) error {
	return h.setUserStatus(w, r, identity.Suspended, identity.Active, "user.unsuspend")
}

type identityCorrectionReq struct {
	Reason        string  `json:"reason"`
	LegalName     *string `json:"legal_name"`
	DateOfBirth   *string `json:"date_of_birth"`
	ApaarABCID    *string `json:"apaar_abc_id"`
	GuardianEmail *string `json:"guardian_email"`
}

// IdentityCorrection is POST /users/{id}/identity-correction (api.md section 5.1).
// Requires user.correct_identity and recent sign-in (internal/reauth).
// Writes AuditEvent user.identity_correct with old, new, and reason, and sends
// an account Notice to the User.
func (h *Handlers) IdentityCorrection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)
	id := r.PathValue("id")
	if !catalogue.IsUUID(id) {
		return web.Problem(web.NotFound, "No such user.")
	}
	ok, err := canPlatform(ctx, h.Pool, caller.User.ID, "user.correct_identity")
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.NotFound, "No such user.")
	}
	if err := reauth.Check(r, reauth.Default); err != nil {
		return err
	}

	var req identityCorrectionReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}

	var errs []web.FieldError
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		errs = append(errs, web.FieldError{Pointer: "/reason", Message: "Required."})
	}
	var dob *time.Time
	if req.DateOfBirth != nil {
		d, err := ist.ParseDate(*req.DateOfBirth)
		if err != nil || d.After(ist.Today()) || d.Year() < 1900 {
			errs = append(errs, web.FieldError{Pointer: "/date_of_birth", Message: "Use YYYY-MM-DD for a valid date of birth."})
		} else {
			dob = &d
		}
	}
	if req.ApaarABCID != nil && !apaarPattern.MatchString(*req.ApaarABCID) {
		errs = append(errs, web.FieldError{Pointer: "/apaar_abc_id", Message: "Letters, digits and hyphens, at most 32."})
	}
	if req.GuardianEmail != nil {
		if a, err := mail.ParseAddress(*req.GuardianEmail); err != nil || a.Address != *req.GuardianEmail {
			errs = append(errs, web.FieldError{Pointer: "/guardian_email", Message: "Not an email address."})
		}
	}
	if req.LegalName == nil && req.DateOfBirth == nil && req.ApaarABCID == nil && req.GuardianEmail == nil {
		errs = append(errs, web.FieldError{Pointer: "/", Message: "Provide at least one field to correct besides reason."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var u *identity.User
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := identity.ForUpdate(ctx, tx, id)
		if db.NotFound(err) {
			return web.Problem(web.NotFound, "No such user.")
		}
		if err != nil {
			return err
		}

		oldVals := map[string]any{}
		newVals := map[string]any{}
		cols := []string{}
		args := []any{cur.ID}
		fields := []string{}

		if req.LegalName != nil {
			oldVals["legal_name"] = cur.LegalName
			newVals["legal_name"] = *req.LegalName
			args = append(args, *req.LegalName)
			cols = append(cols, "legal_name = $"+itoa(len(args)))
			fields = append(fields, "legal_name")
		}
		if dob != nil {
			oldVals["date_of_birth"] = dateString(cur.DateOfBirth)
			newVals["date_of_birth"] = *req.DateOfBirth
			args = append(args, *dob)
			cols = append(cols, "date_of_birth = $"+itoa(len(args)))
			fields = append(fields, "date_of_birth")
		}
		if req.ApaarABCID != nil {
			oldVals["apaar_abc_id"] = cur.ApaarABCID
			newVals["apaar_abc_id"] = *req.ApaarABCID
			args = append(args, *req.ApaarABCID)
			cols = append(cols, "apaar_abc_id = $"+itoa(len(args)))
			fields = append(fields, "apaar_abc_id")
		}
		if req.GuardianEmail != nil {
			oldVals["guardian_email"] = cur.GuardianEmail
			newVals["guardian_email"] = *req.GuardianEmail
			args = append(args, *req.GuardianEmail)
			cols = append(cols, "guardian_email = $"+itoa(len(args)))
			fields = append(fields, "guardian_email")
		}
		slices.Sort(fields)

		// The identity triggers refuse locked fields unless this is set.
		if _, err := tx.Exec(ctx, `SET LOCAL commons.identity_override = 'on'`); err != nil {
			return err
		}
		sql := "UPDATE app_user SET " + strings.Join(cols, ", ") + " WHERE id = $1 RETURNING id"
		u, err = scanUpdated(ctx, tx, tx.QueryRow(ctx, sql, args...))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO notice (user_id, kind, text)
			VALUES ($1, 'account', $2)`,
			u.ID, "Your identity details were updated by an administrator ("+strings.Join(fields, ", ")+"). Reason: "+reason); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     "user.identity_correct",
			ObjectType: "user",
			ObjectID:   u.ID,
			Detail: map[string]any{
				"reason": reason,
				"old":    oldVals,
				"new":    newVals,
			},
		})
	})
	if err != nil {
		return err
	}
	return h.writeOtherUser(w, r, u)
}

func itoa(n int) string {
	return string(rune('0' + n))
}
