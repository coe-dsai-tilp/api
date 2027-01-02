package users

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/identity"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves /users/me and user admin endpoints.
type Handlers struct {
	Pool  *pgxpool.Pool
	Pager *web.Pager
	Log   *slog.Logger
}

func (h *Handlers) writeUser(w http.ResponseWriter, r *http.Request, u *identity.User) error {
	body, err := render(r.Context(), h.Pool, u)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", web.ETag(u.ID, u.UpdatedAt))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, body)
}

// writeOtherUser is writeUser for another User: api.md section 3 leaves out
// notices and onboarding.consent_notices.
func (h *Handlers) writeOtherUser(w http.ResponseWriter, r *http.Request, u *identity.User) error {
	body, err := render(r.Context(), h.Pool, u)
	if err != nil {
		return err
	}
	body.Notices, body.Onboarding.ConsentNotices = nil, nil
	w.Header().Set("ETag", web.ETag(u.ID, u.UpdatedAt))
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, body)
}

// GetMe is GET /users/me: profile, grants, on-boarding state, notices.
func (h *Handlers) GetMe(w http.ResponseWriter, r *http.Request) error {
	return h.writeUser(w, r, auth.Caller(r.Context()).User)
}

// Suggestions is GET /users/me/display-name-suggestions.
func (h *Handlers) Suggestions(w http.ResponseWriter, r *http.Request) error {
	c := auth.Caller(r.Context()).Claims
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"items": identity.SuggestDisplayNames(c.GivenName, c.Name, 5),
	})
}

type consentReq struct {
	Purpose       string `json:"purpose"`
	Action        string `json:"action"`
	NoticeVersion string `json:"notice_version"`
	NoticeSHA256  string `json:"notice_sha256"`
}

type onboardingReq struct {
	DateOfBirth   *string      `json:"date_of_birth"`
	ApaarABCID    *string      `json:"apaar_abc_id"`
	GuardianEmail *string      `json:"guardian_email"`
	Consents      []consentReq `json:"consents"`
}

// The APAAR id format is still to confirm (data model, User). Until then,
// letters, digits and hyphens, at most 32 _(assumed)_.
var apaarPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)

func isMinorOn(dob, today time.Time) bool {
	return dob.After(today.AddDate(-18, 0, 0))
}

// consentSource maps the token's client to the consent ledger's source
// _(assumed: clients named "app" or "...-app" are the mobile app)_.
func consentSource(clientID string) string {
	if clientID == "app" || (len(clientID) > 4 && clientID[len(clientID)-4:] == "-app") {
		return "app"
	}
	return "web"
}

// Onboard is POST /users/me/onboarding (flow 1, steps 4 to 6). In one
// transaction: legal_name from the token, date_of_birth, the consent rows,
// and onboarding_finished_at. Inside the window it may be sent again.
func (h *Handlers) Onboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)
	var req onboardingReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}

	// Step 4: email_verified and email_pattern. Nothing is saved on failure.
	if !caller.Claims.EmailVerified {
		return web.Problem(web.EmailNotAllowed, "The email address is not verified by the identity provider.")
	}
	pattern, err := settings.EmailPattern(ctx, h.Pool)
	if err != nil {
		return err
	}
	if pattern != nil && !pattern.MatchString(caller.Claims.Email) {
		return web.Problem(web.EmailNotAllowed, "This email address may not use the platform.")
	}
	if caller.Claims.Name == "" {
		return web.Problem(web.EmailNotAllowed, "The identity provider sent no name, which on-boarding records as the legal name.")
	}

	// Validate the body.
	var errs []web.FieldError
	var dob time.Time
	if req.DateOfBirth == nil {
		errs = append(errs, web.FieldError{Pointer: "/date_of_birth", Message: "Required."})
	} else if d, err := ist.ParseDate(*req.DateOfBirth); err != nil {
		errs = append(errs, web.FieldError{Pointer: "/date_of_birth", Message: "Use YYYY-MM-DD."})
	} else if d.After(ist.Today()) || d.Year() < 1900 {
		errs = append(errs, web.FieldError{Pointer: "/date_of_birth", Message: "Not a possible date of birth."})
	} else {
		dob = d
	}
	minor := !dob.IsZero() && isMinorOn(dob, ist.Today())
	if minor {
		if req.GuardianEmail == nil {
			errs = append(errs, web.FieldError{Pointer: "/guardian_email", Message: "Required for a learner under 18."})
		}
	}
	if req.GuardianEmail != nil {
		if a, err := mail.ParseAddress(*req.GuardianEmail); err != nil || a.Address != *req.GuardianEmail {
			errs = append(errs, web.FieldError{Pointer: "/guardian_email", Message: "Not an email address."})
		}
	}
	if req.ApaarABCID != nil && !apaarPattern.MatchString(*req.ApaarABCID) {
		errs = append(errs, web.FieldError{Pointer: "/apaar_abc_id", Message: "Letters, digits and hyphens, at most 32."})
	}

	// Consents must name a notice the server offered (flow 1, step 3), and
	// grant every required purpose.
	offered, err := settings.ConsentNotices(ctx, h.Pool)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	granted := map[string]bool{}
	for i, c := range req.Consents {
		p := "/consents/" + strconv.Itoa(i)
		switch {
		case c.Action != "grant" && c.Action != "withdraw":
			errs = append(errs, web.FieldError{Pointer: p + "/action", Message: "grant or withdraw."})
		case seen[c.Purpose]:
			errs = append(errs, web.FieldError{Pointer: p + "/purpose", Message: "One row per purpose."})
		case !slices.ContainsFunc(offered, func(n settings.ConsentNotice) bool {
			return n.Purpose == c.Purpose && n.NoticeVersion == c.NoticeVersion && n.NoticeSHA256 == c.NoticeSHA256
		}):
			errs = append(errs, web.FieldError{Pointer: p, Message: "Not the notice the server offers for this purpose. Read onboarding.consent_notices from GET /users/me."})
		}
		seen[c.Purpose] = true
		if c.Action == "grant" {
			granted[c.Purpose] = true
		}
	}
	for _, n := range offered {
		if n.Required && !granted[n.Purpose] && !slices.ContainsFunc(errs, func(e web.FieldError) bool { return e.Pointer == "/consents" }) {
			errs = append(errs, web.FieldError{Pointer: "/consents", Message: "Consent to " + n.Purpose + " is required to finish on-boarding."})
		}
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var u *identity.User
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := identity.ForUpdate(ctx, tx, caller.User.ID)
		if err != nil {
			return err
		}
		// Redo is allowed only inside the window (flow 1, step 5). The
		// database triggers enforce the same lock.
		if cur.Onboarded() && !cur.IdentityWindowOpen(time.Now()) {
			return web.Problem(web.IdentityLocked, "On-boarding is finished and the window has closed.")
		}
		u, err = scanUpdated(ctx, tx, tx.QueryRow(ctx, `
			UPDATE app_user
			   SET legal_name = $2, date_of_birth = $3, guardian_email = $4,
			       apaar_abc_id = coalesce($5, apaar_abc_id), email = $6,
			       onboarding_finished_at = coalesce(onboarding_finished_at, now())
			 WHERE id = $1
			RETURNING id`, cur.ID, caller.Claims.Name, dob, req.GuardianEmail, req.ApaarABCID, caller.Claims.Email))
		if err != nil {
			return err
		}
		fields := []string{"legal_name", "date_of_birth"}
		if req.GuardianEmail != nil {
			fields = append(fields, "guardian_email")
		}
		if req.ApaarABCID != nil {
			fields = append(fields, "apaar_abc_id")
		}
		// Personal data stays out of the audit detail: field names only.
		if err := audit.Write(ctx, tx, audit.Event{
			Actor: u.ID, Action: "user.onboard", ObjectType: "user", ObjectID: u.ID,
			Detail: map[string]any{"fields": fields, "redo": cur.Onboarded()},
		}); err != nil {
			return err
		}
		for _, c := range req.Consents {
			var id string
			if err := tx.QueryRow(ctx, `
				INSERT INTO consent (user_id, notice_version, notice_sha256, purpose, action, source)
				VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
				u.ID, c.NoticeVersion, c.NoticeSHA256, c.Purpose, c.Action, consentSource(caller.Claims.ClientID)).Scan(&id); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Event{
				Actor: u.ID, Action: "consent." + c.Action, ObjectType: "consent", ObjectID: id,
				Detail: map[string]any{"purpose": c.Purpose, "notice_version": c.NoticeVersion},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if u.IsMinor != nil && *u.IsMinor {
		// Flow 1, step 6 and flow 4: the guardian is told of enrolments. The
		// email path is not designed yet (audit finding C-09).
		h.Log.InfoContext(ctx, "minor on-boarded; guardian messages are not built yet", "user", u.ID)
	}
	return h.writeUser(w, r, u)
}

// scanUpdated re-reads the whole User after an UPDATE ... RETURNING id.
func scanUpdated(ctx context.Context, tx pgx.Tx, row pgx.Row) (*identity.User, error) {
	var id string
	if err := row.Scan(&id); err != nil {
		return nil, err
	}
	return identity.ByID(ctx, tx, id)
}

// readOnly are User fields a client may see but never set through PATCH.
var readOnly = []string{"id", "legal_name", "is_minor", "email", "apaar_locks_at", "status",
	"onboarding", "grants", "notices", "created_at", "updated_at"}

// PatchMe is PATCH /users/me (api.md section 5.1): a JSON Merge Patch of
// display_name, meta, date_of_birth (inside the window), apaar_abc_id (until
// apaar_locks_at) and guardian_email. Needs If-Match.
func (h *Handlers) PatchMe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)
	var patch map[string]json.RawMessage
	if _, err := web.ReadBody(r, &patch, false, web.MediaMergePatch); err != nil {
		return err
	}

	var errs []web.FieldError
	set := map[string]any{}
	isNull := func(b json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(b), []byte("null")) }
	for k, v := range patch {
		p := "/" + k
		switch {
		case k == "display_name":
			var s string
			if isNull(v) || json.Unmarshal(v, &s) != nil || !identity.ValidDisplayName(s) {
				errs = append(errs, web.FieldError{Pointer: p, Message: "1 to 64 characters with at least one letter. It cannot be cleared."})
				continue
			}
			set[k] = s
		case k == "meta":
			if isNull(v) {
				set[k] = map[string]any{}
				continue
			}
			var m map[string]any
			if json.Unmarshal(v, &m) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Must be an object."})
				continue
			}
			if _, ok := m["erasure_from"]; ok {
				errs = append(errs, web.FieldError{Pointer: p + "/erasure_from", Message: "Written by the server."})
				continue
			}
			set[k] = mergePatch(caller.User.Meta, m)
		case k == "date_of_birth":
			var s string
			if isNull(v) || json.Unmarshal(v, &s) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Use YYYY-MM-DD. It cannot be cleared."})
				continue
			}
			d, err := ist.ParseDate(s)
			if err != nil || d.After(ist.Today()) || d.Year() < 1900 {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Not a possible date of birth."})
				continue
			}
			set[k] = d
		case k == "apaar_abc_id":
			if isNull(v) {
				set[k] = nil
				continue
			}
			var s string
			if json.Unmarshal(v, &s) != nil || !apaarPattern.MatchString(s) {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Letters, digits and hyphens, at most 32."})
				continue
			}
			set[k] = s
		case k == "guardian_email":
			if isNull(v) {
				if caller.User.IsMinor != nil && *caller.User.IsMinor {
					errs = append(errs, web.FieldError{Pointer: p, Message: "Required for a learner under 18."})
					continue
				}
				set[k] = nil
				continue
			}
			var s string
			if json.Unmarshal(v, &s) != nil {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Not an email address."})
				continue
			}
			if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
				errs = append(errs, web.FieldError{Pointer: p, Message: "Not an email address."})
				continue
			}
			set[k] = s
		case slices.Contains(readOnly, k):
			errs = append(errs, web.FieldError{Pointer: p, Message: "Read-only."})
		default:
			errs = append(errs, web.FieldError{Pointer: p, Message: "Unknown field."})
		}
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var u *identity.User
	err := db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		cur, err := identity.ForUpdate(ctx, tx, caller.User.ID)
		if err != nil {
			return err
		}
		if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
			return err
		}
		if _, ok := set["date_of_birth"]; ok && !cur.IdentityWindowOpen(time.Now()) {
			return web.Problem(web.IdentityLocked, "date_of_birth is locked. Only an audited identity correction can change it now.")
		}
		if _, ok := set["meta"]; ok {
			// Re-merge against the locked row, not the one read at sign-in.
			var m map[string]any
			_ = json.Unmarshal(patch["meta"], &m)
			if m != nil {
				set["meta"] = mergePatch(cur.Meta, m)
			}
		}
		if len(set) == 0 {
			u = cur
			return nil
		}
		// Column names come from the fixed switch above, never from input.
		cols := []string{}
		args := []any{cur.ID}
		for _, k := range []string{"display_name", "meta", "date_of_birth", "apaar_abc_id", "guardian_email"} {
			if v, ok := set[k]; ok {
				args = append(args, v)
				cols = append(cols, k+" = $"+strconv.Itoa(len(args)))
			}
		}
		sql := "UPDATE app_user SET " + strings.Join(cols, ", ") + " WHERE id = $1 RETURNING id"
		if u, err = scanUpdated(ctx, tx, tx.QueryRow(ctx, sql, args...)); err != nil {
			return err
		}
		fields := make([]string, 0, len(set))
		for k := range set {
			fields = append(fields, k)
		}
		slices.Sort(fields)
		return audit.Write(ctx, tx, audit.Event{
			Actor: u.ID, Action: "user.update", ObjectType: "user", ObjectID: u.ID,
			Detail: map[string]any{"fields": fields},
		})
	})
	if err != nil {
		return err
	}
	return h.writeUser(w, r, u)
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
