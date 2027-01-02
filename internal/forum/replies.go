package forum

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/web"
)

func replyViewForCaller(rep ReplyRecord, th ThreadRecord, state requestState) ReplyView {
	handler := isThreadHandler(state.Grants, state.Caller.ID, th)
	v := rep.view()
	if !handler && rep.Status == "removed" {
		v.Body = ""
	}
	v.ETag = web.ETag(rep.ID, rep.UpdatedAt)
	inWindow := th.Type != "staff_note" || time.Since(rep.CreatedAt) < 5*time.Minute
	editableType := th.Type == "discussion" || th.Type == "staff_note"
	v.Can = &ReplyCan{
		Edit:     !state.Caller.Suspended && rep.AuthorID == state.Caller.ID && rep.Status == "visible" && th.Status == "open" && editableType && inWindow,
		Moderate: !state.Caller.Suspended && handler && th.Type != "staff_note" && rep.Status != "removed",
	}
	return v
}

func (s *Server) listReplies(w http.ResponseWriter, r *http.Request, db inTx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	state := callerState(r.Context())
	var th ThreadRecord
	var page web.List[ReplyRecord]
	var names map[string]string
	if err := db(func(tx Tx) error {
		var err error
		if th, err = tx.GetThread(r.Context(), ident); err != nil {
			return err
		}
		if state.Caller.Suspended && (th.Type != "grievance" || th.AuthorID != state.Caller.ID) {
			return web.Problem(web.UserSuspended, "Suspended users may only read replies on their own grievances.")
		}
		bind := "GET /forum/api/v1/threads/" + th.ID + "/replies:" + state.Caller.ID
		pg, err := s.pager().Parse(r, bind, web.HardCeiling)
		if err != nil {
			return err
		}
		f := ListFilter{Limit: pg.Limit + 1}
		if len(pg.After) == 2 {
			t, err := time.Parse(time.RFC3339Nano, pg.After[0])
			if err != nil || !isUUID(pg.After[1]) {
				return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
			}
			f.AfterTime, f.AfterID = &t, pg.After[1]
		}
		rows, err := tx.ListReplies(r.Context(), th.ID, f)
		if err != nil {
			return err
		}
		page = web.Finish(s.pager(), pg, rows, func(rep ReplyRecord) []string {
			return []string{rep.CreatedAt.UTC().Format(time.RFC3339Nano), rep.ID}
		})
		ids := make([]string, 0, len(page.Items))
		for _, rep := range page.Items {
			ids = append(ids, rep.AuthorID)
		}
		names = s.storedNames(r.Context(), tx, ids)
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	items := make([]ReplyView, 0, len(page.Items))
	for _, rep := range page.Items {
		rep.AuthorName = names[rep.AuthorID]
		items = append(items, replyViewForCaller(rep, th, state))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[ReplyView]{Items: items, NextCursor: page.NextCursor})
}

func (s *Server) createReply(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var body struct {
		Body     string `json:"body"`
		Internal bool   `json:"internal"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.Body = strings.TrimSpace(body.Body)
	if n := utf8.RuneCountInString(body.Body); n < 1 || n > 10000 {
		return web.InvalidField("/body", "Body must have 1 to 10000 characters.")
	}
	th, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended && (th.Type != "grievance" || th.AuthorID != state.Caller.ID || body.Internal) {
		return web.Problem(web.UserSuspended, "Suspended users may only reply to their own grievances.")
	}
	if th.Status != "open" && th.Status != "in_progress" {
		return web.Problem(ThreadClosed, "This thread is closed for replies.")
	}
	if body.Internal && (th.Type == "staff_note" || !isThreadHandler(state.Grants, state.Caller.ID, th)) {
		return web.Problem(web.Forbidden, "Only a handler may post an internal reply.")
	}
	if err := tx.UpsertUser(r.Context(), state.Caller.ID, state.Caller.DisplayName); err != nil {
		return err
	}
	rep, err := tx.CreateReply(r.Context(), th.ID, state.Caller.ID, body.Internal, body.Body)
	if err != nil {
		return err
	}
	rep.AuthorName = state.Caller.DisplayName
	w.Header().Set("Location", "/forum/api/v1/replies/"+rep.ID)
	w.Header().Set("ETag", web.ETag(rep.ID, rep.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, replyViewForCaller(rep, th, state))
}

// oneReply answers with the reply that fn changes. fn gives its thread too.
func (s *Server) oneReply(fn func(r *http.Request, tx Tx, out *ReplyRecord, th *ThreadRecord) error) userHandler {
	return func(w http.ResponseWriter, r *http.Request, db inTx) error {
		var out ReplyRecord
		var th ThreadRecord
		var names map[string]string
		if err := db(func(tx Tx) error {
			if err := fn(r, tx, &out, &th); err != nil {
				return err
			}
			names = s.storedNames(r.Context(), tx, []string{out.AuthorID})
			return nil
		}); err != nil {
			return err
		}
		s.askNames(r.Context(), names)
		out.AuthorName = names[out.AuthorID]
		w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, replyViewForCaller(out, th, callerState(r.Context())))
	}
}

func (s *Server) patchReply(r *http.Request, tx Tx, out *ReplyRecord, th *ThreadRecord) error {
	id := r.PathValue("id")
	if !isUUID(id) {
		return web.Problem(web.NotFound, "No such reply.")
	}
	var body struct {
		Body string `json:"body"`
	}
	if err := readPatchJSON(r, &body); err != nil {
		return err
	}
	body.Body = strings.TrimSpace(body.Body)
	if n := utf8.RuneCountInString(body.Body); n < 1 || n > 10000 {
		return web.InvalidField("/body", "Body must have 1 to 10000 characters.")
	}
	cur, locked, err := lockedReply(r.Context(), tx, id)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not edit replies.")
	}
	if cur.AuthorID != state.Caller.ID {
		return web.Problem(web.Forbidden, "Only the reply author may edit a reply.")
	}
	if *th, err = tx.GetThread(r.Context(), cur.ThreadID); err != nil {
		return err
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.UpdateReply(r.Context(), cur.ID, body.Body)
	return err
}

func (s *Server) setReplyStatus(r *http.Request, tx Tx, out *ReplyRecord, th *ThreadRecord) error {
	id := r.PathValue("id")
	if !isUUID(id) {
		return web.Problem(web.NotFound, "No such reply.")
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.Status = strings.TrimSpace(body.Status)
	if body.Status != "visible" && body.Status != "hidden" && body.Status != "removed" {
		return web.InvalidField("/status", "Status must be visible, hidden, or removed.")
	}
	cur, locked, err := lockedReply(r.Context(), tx, id)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if *th, err = tx.GetThread(r.Context(), cur.ThreadID); err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not change reply status.")
	}
	if th.Type == "staff_note" || !isThreadHandler(state.Grants, state.Caller.ID, *th) {
		return web.Problem(web.Forbidden, "Only a handler may change reply status.")
	}
	if cur.Status == "removed" && body.Status != "removed" {
		return web.Problem(web.InvalidTransition, "A removed reply stays removed.")
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.SetReplyStatus(r.Context(), cur.ID, body.Status)
	return err
}
