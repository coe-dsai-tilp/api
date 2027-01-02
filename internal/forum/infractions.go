package forum

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/web"
)

type createInfractionRequest struct {
	UserID   string `json:"user_id"`
	Run      string `json:"run"`
	ReportID string `json:"report_id"`
	Reason   string `json:"reason"`
	Body     string `json:"body"`
}

func (s *Server) createInfraction(w http.ResponseWriter, r *http.Request, db inTx) error {
	var req createInfractionRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.UserID = strings.ToLower(strings.TrimSpace(req.UserID))
	req.Run = strings.TrimSpace(req.Run)
	req.ReportID = strings.ToLower(strings.TrimSpace(req.ReportID))
	req.Reason = strings.TrimSpace(req.Reason)
	req.Body = strings.TrimSpace(req.Body)

	var errs []web.FieldError
	if !isUUID(req.UserID) {
		errs = append(errs, web.FieldError{Pointer: "/user_id", Message: "User id must be a UUID."})
	}
	if !validReasons[req.Reason] {
		errs = append(errs, web.FieldError{Pointer: "/reason", Message: "Reason must be abuse, copyright, privacy, or other."})
	}
	if n := utf8.RuneCountInString(req.Body); n < 1 || n > 10000 {
		errs = append(errs, web.FieldError{Pointer: "/body", Message: "Body must have 1 to 10000 characters."})
	}
	if req.ReportID != "" && !isUUID(req.ReportID) {
		errs = append(errs, web.FieldError{Pointer: "/report_id", Message: "Report id must be a UUID."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users cannot record infractions.")
	}
	if req.UserID == state.Caller.ID {
		return web.InvalidField("/user_id", "You cannot record an infraction against yourself.")
	}

	var scope *RunScope
	if req.Run != "" && req.ReportID == "" {
		found, err := s.findRun(r.Context(), req.Run)
		if err != nil {
			return err
		}
		scope = found
	}
	var rec InfractionRecord
	var names map[string]string
	if err := db(func(tx Tx) error {
		var runID, courseID, orgID, reportID *string
		if req.ReportID != "" {
			reportID = &req.ReportID
			rpt, err := tx.GetThread(r.Context(), req.ReportID)
			if err != nil {
				return err
			}
			if rpt.Type != "post_report" {
				return web.InvalidField("/report_id", "Report must be a post report.")
			}
			if rpt.AuthorID == state.Caller.ID {
				return web.Problem(web.Forbidden, "The person who filed a report cannot record an infraction from it.")
			}
			scope = scopeFor(rpt.RunID, rpt.CourseID, rpt.OrgID)
			runID, courseID, orgID = rpt.RunID, rpt.CourseID, rpt.OrgID
		} else if scope != nil {
			runID, courseID, orgID = &scope.Run.ID, &scope.Course.ID, &scope.Org.ID
		}

		if !allowed(state.Grants, "infraction.record", scope) {
			return web.Problem(web.Forbidden, "You may not record an infraction at this scope.")
		}
		if err := tx.UpsertUser(r.Context(), state.Caller.ID, state.Caller.DisplayName); err != nil {
			return err
		}
		var err error
		rec, err = tx.CreateInfraction(r.Context(), NewInfraction{
			UserID:     req.UserID,
			RunID:      runID,
			CourseID:   courseID,
			OrgID:      orgID,
			ReportID:   reportID,
			Reason:     req.Reason,
			Body:       req.Body,
			RecordedBy: state.Caller.ID,
		})
		if err != nil {
			return err
		}
		names = s.storedNames(r.Context(), tx, []string{rec.UserID, rec.RecordedBy})
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	rec.UserName = names[rec.UserID]
	rec.RecordedName = names[rec.RecordedBy]

	w.Header().Set("Location", "/forum/api/v1/infractions/"+rec.ID)
	w.Header().Set("ETag", web.ETag(rec.ID, rec.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, rec.view())
}

// oneInfraction answers with the infraction that fn reads or changes.
func (s *Server) oneInfraction(fn func(r *http.Request, tx Tx, out *InfractionRecord) error) userHandler {
	return func(w http.ResponseWriter, r *http.Request, db inTx) error {
		var out InfractionRecord
		var names map[string]string
		if err := db(func(tx Tx) error {
			if err := fn(r, tx, &out); err != nil {
				return err
			}
			names = s.storedNames(r.Context(), tx, []string{out.UserID, out.RecordedBy})
			return nil
		}); err != nil {
			return err
		}
		s.askNames(r.Context(), names)
		out.UserName = names[out.UserID]
		out.RecordedName = names[out.RecordedBy]
		w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, out.view())
	}
}

func (s *Server) getInfraction(r *http.Request, tx Tx, out *InfractionRecord) error {
	ident := r.PathValue("id")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such infraction.")
	}
	var err error
	if *out, err = tx.GetInfraction(r.Context(), ident); err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended && out.UserID != state.Caller.ID {
		return web.Problem(web.UserSuspended, "Suspended users may only view their own infractions.")
	}
	return nil
}

func (s *Server) listInfractions(w http.ResponseWriter, r *http.Request, db inTx) error {
	q := r.URL.Query()
	userID := strings.ToLower(strings.TrimSpace(q.Get("user")))
	run := strings.TrimSpace(q.Get("run"))
	status := strings.TrimSpace(q.Get("status"))
	if userID != "" && !isUUID(userID) {
		return web.InvalidField("?user", "User id must be a UUID.")
	}
	if status != "" && status != "active" && status != "overturned" {
		return web.InvalidField("?status", "Status must be active or overturned.")
	}
	if run != "" && !isUUID(run) {
		found, err := s.findRun(r.Context(), run)
		if err != nil {
			return err
		}
		run = found.Run.ID
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		if userID != state.Caller.ID {
			return web.Problem(web.UserSuspended, "Suspended users may only list their own infractions.")
		}
	}
	bind := "GET /forum/api/v1/infractions:" + state.Caller.ID + ":" + userID + ":" + run + ":" + status
	pg, err := s.pager().Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}
	f := InfractionFilter{UserID: userID, RunID: strings.ToLower(run), Status: status, Limit: pg.Limit + 1}
	if len(pg.After) == 2 {
		t, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil || !isUUID(pg.After[1]) {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		f.AfterTime, f.AfterID = &t, pg.After[1]
	}
	var page web.List[InfractionRecord]
	var names map[string]string
	if err := db(func(tx Tx) error {
		rows, err := tx.ListInfractions(r.Context(), f)
		if err != nil {
			return err
		}
		page = web.Finish(s.pager(), pg, rows, func(it InfractionRecord) []string {
			return []string{it.CreatedAt.UTC().Format(time.RFC3339Nano), it.ID}
		})
		ids := make([]string, 0, len(page.Items)*2)
		for _, it := range page.Items {
			ids = append(ids, it.UserID, it.RecordedBy)
		}
		names = s.storedNames(r.Context(), tx, ids)
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	items := make([]InfractionView, 0, len(page.Items))
	for _, it := range page.Items {
		it.UserName = names[it.UserID]
		it.RecordedName = names[it.RecordedBy]
		items = append(items, it.view())
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[InfractionView]{Items: items, NextCursor: page.NextCursor})
}

func (s *Server) overturnInfraction(r *http.Request, tx Tx, out *InfractionRecord) error {
	ident := r.PathValue("id")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such infraction.")
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users cannot overturn infractions.")
	}
	cur, locked, err := lockedInfraction(r.Context(), tx, ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if cur.Status == "overturned" {
		return web.Problem(web.InvalidTransition, "This infraction is already overturned.")
	}
	if cur.RecordedBy == state.Caller.ID {
		return web.Problem(web.Forbidden, "The person who recorded an infraction cannot overturn it.")
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.OverturnInfraction(r.Context(), cur.ID)
	return err
}
