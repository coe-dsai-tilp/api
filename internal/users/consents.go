package users

import (
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type consentJSON struct {
	ID            string   `json:"id"`
	Purpose       string   `json:"purpose"`
	Action        string   `json:"action"`
	NoticeVersion string   `json:"notice_version"`
	NoticeSHA256  string   `json:"notice_sha256"`
	Source        string   `json:"source"`
	RecordedAt    ist.Time `json:"recorded_at"`
	GivenBy       *userRef `json:"given_by"`
	CreatedAt     ist.Time `json:"created_at"`
}

<<<<<<< HEAD
type userRef struct {
	ID string `json:"id"`
}

type noticeRef struct {
=======
type consentCurrentNotice struct {
>>>>>>> 19b169b (24 bugs rectified)
	NoticeVersion string `json:"notice_version"`
	NoticeSHA256  string `json:"notice_sha256"`
}

<<<<<<< HEAD
// consentState is the current state of one purpose (api.md section 3).
type consentState struct {
	Purpose       string     `json:"purpose"`
	Required      bool       `json:"required"`
	Granted       bool       `json:"granted"`
	RecordedAt    ist.Time   `json:"recorded_at"`
	NoticeVersion *string    `json:"notice_version"`
	NoticeSHA256  *string    `json:"notice_sha256"`
	CurrentNotice *noticeRef `json:"current_notice"`
	NeedsConsent  bool       `json:"needs_consent"`
}

const consentSelect = `
	SELECT id, purpose, action, notice_version, notice_sha256, source, recorded_at, given_by::text, created_at
	  FROM consent`

func scanConsent(row pgx.Row) (consentJSON, time.Time, error) {
	var c consentJSON
	var recorded, created time.Time
	var by *string
	err := row.Scan(&c.ID, &c.Purpose, &c.Action, &c.NoticeVersion, &c.NoticeSHA256, &c.Source, &recorded, &by, &created)
	if by != nil {
		c.GivenBy = &userRef{ID: *by}
	}
	c.RecordedAt, c.CreatedAt = ist.Of(recorded), ist.Of(created)
	return c, recorded, err
}

// consentStates has one entry per purpose. With several languages, the
// current notice is the one in the language last recorded, else the first.
func consentStates(offered []settings.ConsentNotice, latest map[string]consentJSON) []consentState {
	out := []consentState{}
	for _, purpose := range []string{"platform_use", "marketing"} {
		st := consentState{Purpose: purpose}
		row, has := latest[purpose]
		current := false
		for _, n := range offered {
			if n.Purpose != purpose {
				continue
			}
			match := has && n.NoticeVersion == row.NoticeVersion && n.NoticeSHA256 == row.NoticeSHA256
			current = current || match
			st.Required = st.Required || n.Required
			if st.CurrentNotice == nil || match {
				st.CurrentNotice = &noticeRef{n.NoticeVersion, n.NoticeSHA256}
			}
		}
		if has {
			st.Granted = row.Action == "grant"
			st.RecordedAt = row.RecordedAt
			st.NoticeVersion, st.NoticeSHA256 = &row.NoticeVersion, &row.NoticeSHA256
			st.NeedsConsent = st.Granted && st.CurrentNotice != nil && !current
		}
		out = append(out, st)
	}
	return out
=======
type consentStateJSON struct {
	Purpose       string               `json:"purpose"`
	Required      bool                 `json:"required"`
	Granted       bool                 `json:"granted"`
	RecordedAt    ist.Time             `json:"recorded_at"`
	NoticeVersion *string              `json:"notice_version"`
	NoticeSHA256  *string              `json:"notice_sha256"`
	CurrentNotice consentCurrentNotice `json:"current_notice"`
	NeedsConsent  bool                 `json:"needs_consent"`
>>>>>>> 19b169b (24 bugs rectified)
}

// ListConsents is GET /users/me/consents (api.md section 5.1):
// Returns {state, items, next_cursor}. The cursor pages items only;
// state is always the whole current state per purpose.
func (h *Handlers) ListConsents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	bind := "GET /users/me/consents:" + caller.User.ID
	pg, err := h.Pager.Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}

	// 1. Current state per purpose (latest row per purpose), always whole.
	stateRows, err := h.Pool.Query(ctx, `
		SELECT DISTINCT ON (purpose) id, purpose, action, notice_version, notice_sha256, source, recorded_at, given_by::text, created_at
		  FROM consent
		 WHERE user_id = $1
		 ORDER BY purpose, recorded_at DESC, id DESC`, caller.User.ID)
	if err != nil {
		return err
	}
	defer stateRows.Close()

<<<<<<< HEAD
	latest := map[string]consentJSON{}
=======
	stateByPurpose := map[string]consentJSON{}
>>>>>>> 19b169b (24 bugs rectified)
	for stateRows.Next() {
		c, _, err := scanConsent(stateRows)
		if err != nil {
			return err
		}
<<<<<<< HEAD
		latest[c.Purpose] = c
=======
		c.CreatedAt = ist.Of(created)
		stateByPurpose[c.Purpose] = c
>>>>>>> 19b169b (24 bugs rectified)
	}
	if err := stateRows.Err(); err != nil {
		return err
	}
	offered, err := settings.ConsentNotices(ctx, h.Pool)
	if err != nil {
		return err
	}
<<<<<<< HEAD
=======
	state := make([]consentStateJSON, 0, len(offered))
	for _, notice := range offered {
		s := consentStateJSON{
			Purpose:       notice.Purpose,
			Required:      notice.Required,
			CurrentNotice: consentCurrentNotice{NoticeVersion: notice.NoticeVersion, NoticeSHA256: notice.NoticeSHA256},
		}
		if last, ok := stateByPurpose[notice.Purpose]; ok {
			s.Granted = last.Action == "grant"
			s.RecordedAt = last.CreatedAt
			version, hash := last.NoticeVersion, last.NoticeSHA256
			s.NoticeVersion, s.NoticeSHA256 = &version, &hash
			s.NeedsConsent = s.Granted &&
				(version != notice.NoticeVersion || hash != notice.NoticeSHA256)
		}
		state = append(state, s)
	}
>>>>>>> 19b169b (24 bugs rectified)

	// 2. Paginated history ledger, newest first.
	var rows pgx.Rows
	if len(pg.After) == 2 {
		curTime, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		rows, err = h.Pool.Query(ctx, consentSelect+`
			 WHERE user_id = $1 AND (recorded_at, id) < ($2, $3)
			 ORDER BY recorded_at DESC, id DESC
			 LIMIT $4`, caller.User.ID, curTime, pg.After[1], pg.Limit+1)
		if err != nil {
			return err
		}
	} else {
		rows, err = h.Pool.Query(ctx, consentSelect+`
			 WHERE user_id = $1
			 ORDER BY recorded_at DESC, id DESC
			 LIMIT $2`, caller.User.ID, pg.Limit+1)
		if err != nil {
			return err
		}
	}
	defer rows.Close()

	type consentRow struct {
		consentJSON
		sortTime time.Time
	}
	items := []consentRow{}
	for rows.Next() {
		c, recorded, err := scanConsent(rows)
		if err != nil {
			return err
		}
		items = append(items, consentRow{c, recorded})
	}
	if err := rows.Err(); err != nil {
		return err
	}

	out := web.Finish(h.Pager, pg, items, func(cr consentRow) []string {
		return []string{cr.sortTime.UTC().Format(time.RFC3339Nano), cr.ID}
	})

	result := make([]consentJSON, len(out.Items))
	for i, cr := range out.Items {
		result[i] = cr.consentJSON
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		"state":       consentStates(offered, latest),
		"items":       result,
		"next_cursor": out.NextCursor,
	})
}

// CreateConsent is POST /users/me/consents (api.md section 5.1):
// Appends one consent row. The notice must be the current one for the purpose,
// else 422. Withdrawing platform_use here is 422 (it is erasure). Returns 201,
// no Location header.
func (h *Handlers) CreateConsent(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx)

	var req consentReq
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}

	var errs []web.FieldError
	if req.Action != "grant" && req.Action != "withdraw" {
		errs = append(errs, web.FieldError{Pointer: "/action", Message: "grant or withdraw."})
	}
	if req.Purpose == "platform_use" && req.Action == "withdraw" {
		errs = append(errs, web.FieldError{Pointer: "/action", Message: "Withdrawing platform_use requires account erasure (POST /users/me/erasure)."})
	}

	offered, err := settings.ConsentNotices(ctx, h.Pool)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(offered, func(n settings.ConsentNotice) bool {
		return n.Purpose == req.Purpose && n.NoticeVersion == req.NoticeVersion && n.NoticeSHA256 == req.NoticeSHA256
	}) {
		errs = append(errs, web.FieldError{Pointer: "/notice_version", Message: "Not the current notice offered by the server for this purpose."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	var out consentJSON
	source := consentSource(caller.Claims.ClientID)
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		var err error
		out, _, err = scanConsent(tx.QueryRow(ctx, `
			INSERT INTO consent (user_id, notice_version, notice_sha256, purpose, action, source)
			VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING id, purpose, action, notice_version, notice_sha256, source, recorded_at, given_by::text, created_at`,
			caller.User.ID, req.NoticeVersion, req.NoticeSHA256, req.Purpose, req.Action, source))
		if err != nil {
			return err
		}

		return audit.Write(ctx, tx, audit.Event{
			Actor:      caller.User.ID,
			Action:     "consent." + req.Action,
			ObjectType: "consent",
			ObjectID:   out.ID,
			Detail:     map[string]any{"purpose": req.Purpose, "notice_version": req.NoticeVersion},
		})
	})
	if err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, out)
}
