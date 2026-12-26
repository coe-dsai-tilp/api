package forum

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coe-dsai-tilp/api/internal/web"
)

type createThreadRequest struct {
	Type     string `json:"type"`
	Run      string `json:"run"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Audience string `json:"audience"`
	Subject  *struct {
		Type string `json:"type"`
		Ref  string `json:"ref"`
	} `json:"subject"`
	Target *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"target"`
}

var (
	validSubjectTypes = map[string]bool{
		"run": true, "item": true, "course": true, "user": true, "enrolment": true,
	}
	validAudiences = map[string]bool{
		"authors": true, "moderators": true, "admins": true,
	}
	typeStatuses = map[string]map[string]bool{
		"discussion":     {"open": true, "locked": true, "hidden": true, "removed": true},
		"post_report":    {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"content_report": {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"grievance":      {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"staff_note":     {"open": true, "closed": true},
	}
)

func (s *Server) createThread(w http.ResponseWriter, r *http.Request, tx Tx) error {
	var req createThreadRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Type = strings.TrimSpace(req.Type)
	req.Run = strings.TrimSpace(req.Run)
	req.Title = strings.TrimSpace(req.Title)
	req.Body = strings.TrimSpace(req.Body)
	req.Audience = strings.TrimSpace(req.Audience)

	var errs []web.FieldError
	if _, ok := typeStatuses[req.Type]; !ok {
		errs = append(errs, web.FieldError{Pointer: "/type", Message: "Unknown thread type."})
	}
	if n := utf8.RuneCountInString(req.Title); n < 1 || n > 200 {
		errs = append(errs, web.FieldError{Pointer: "/title", Message: "Title must have 1 to 200 characters."})
	}
	if n := utf8.RuneCountInString(req.Body); n < 1 || n > 10000 {
		errs = append(errs, web.FieldError{Pointer: "/body", Message: "Body must have 1 to 10000 characters."})
	}
	if (req.Type == "discussion" || req.Type == "post_report" || req.Type == "content_report") && req.Run == "" {
		errs = append(errs, web.FieldError{Pointer: "/run", Message: "A run is required for this thread type."})
	}
	if req.Type == "staff_note" {
		if !validAudiences[req.Audience] {
			errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Audience must be authors, moderators, or admins."})
		}
	} else if req.Audience != "" {
		errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Audience is only allowed for staff notes."})
	}

	var subjectType, subjectRef *string
	if req.Subject != nil {
		st := strings.TrimSpace(req.Subject.Type)
		sr := strings.TrimSpace(req.Subject.Ref)
		if !validSubjectTypes[st] {
			errs = append(errs, web.FieldError{Pointer: "/subject/type", Message: "Subject type must be run, item, course, user, or enrolment."})
		}
		if n := utf8.RuneCountInString(sr); n < 1 || n > 100 {
			errs = append(errs, web.FieldError{Pointer: "/subject/ref", Message: "Subject ref must have 1 to 100 characters."})
		}
		subjectType, subjectRef = &st, &sr
	}

	var targetThread, targetReply *string
	if req.Type == "post_report" {
		if req.Target == nil {
			errs = append(errs, web.FieldError{Pointer: "/target", Message: "A target thread or reply is required for a post report."})
		} else {
			tid := strings.TrimSpace(req.Target.ID)
			if !isUUID(tid) {
				errs = append(errs, web.FieldError{Pointer: "/target/id", Message: "Target id must be a UUID."})
			}
			switch req.Target.Kind {
			case "thread":
				targetThread = &tid
			case "reply":
				targetReply = &tid
			default:
				errs = append(errs, web.FieldError{Pointer: "/target/kind", Message: "Target kind must be thread or reply."})
			}
		}
	} else if req.Target != nil {
		errs = append(errs, web.FieldError{Pointer: "/target", Message: "Target is only allowed for post reports."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	state := callerState(r.Context())
	if state.Caller.Suspended && req.Type != "grievance" {
		return web.Problem(web.UserSuspended, "Suspended users may only file grievances.")
	}

	var runID, courseID, orgID *string
	var scope *RunScope
	if req.Run != "" {
		found, err := s.Core.RunScope(r.Context(), req.Run, web.RequestID(r.Context()))
		if err != nil {
			return coreProblem(err)
		}
		scope = &found
		runID, courseID, orgID = &scope.Run.ID, &scope.Course.ID, &scope.Org.ID
	}

	var audience *string
	if req.Audience != "" {
		audience = &req.Audience
	}

	switch req.Type {
	case "discussion":
		if !allowed(state.Grants, "post.create", scope) {
			return web.Problem(web.Forbidden, "You may not create a discussion in this run.")
		}
	case "post_report":
		if !allowed(state.Grants, "post.read", scope) {
			return web.Problem(web.Forbidden, "You may not report a post in this run.")
		}
	case "content_report":
		if !allowed(state.Grants, "content.read", scope) {
			return web.Problem(web.Forbidden, "You may not report content in this run.")
		}
	case "grievance":
		// Any authenticated user (including suspended) may file a grievance.
	case "staff_note":
		if !allowed(state.Grants, "note.write", scope) || !isHandler(state.Grants, "staff_note", audience, scope) {
			return web.Problem(web.Forbidden, "You may not create a staff note with this audience.")
		}
	}

	if err := tx.UpsertUser(r.Context(), state.Caller.ID, state.Caller.DisplayName); err != nil {
		return err
	}
	out, err := tx.CreateThread(r.Context(), NewThread{
		Type:           req.Type,
		RunID:          runID,
		CourseID:       courseID,
		OrgID:          orgID,
		SubjectType:    subjectType,
		SubjectRef:     subjectRef,
		TargetThreadID: targetThread,
		TargetReplyID:  targetReply,
		Audience:       audience,
		AuthorID:       state.Caller.ID,
		Title:          req.Title,
		Body:           req.Body,
	})
	if err != nil {
		return err
	}
	out.AuthorName = state.Caller.DisplayName

	w.Header().Set("Location", "/forum/api/v1/threads/"+out.ID)
	w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, out.view())
}

func scopeFor(runID, courseID, orgID *string) *RunScope {
	if runID == nil || courseID == nil || orgID == nil {
		return nil
	}
	scope := &RunScope{}
	scope.Run.ID, scope.Course.ID, scope.Org.ID = *runID, *courseID, *orgID
	return scope
}

func (s *Server) getThread(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	out, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	s.hydrateThreadNames(r.Context(), tx, &out)
	w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, out.view())
}

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request, tx Tx) error {
	q := r.URL.Query()
	typ := strings.TrimSpace(q.Get("type"))
	run := strings.TrimSpace(q.Get("run"))
	status := strings.TrimSpace(q.Get("status"))
	query := strings.TrimSpace(q.Get("q"))
	state := callerState(r.Context())
	bind := "GET /forum/api/v1/threads:" + state.Caller.ID + ":" + typ + ":" + run + ":" + status + ":" + query
	pg, err := s.pager().Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}
	return s.queryThreads(w, r, tx, pg, typ, run, status, query)
}

func (s *Server) searchThreads(w http.ResponseWriter, r *http.Request, tx Tx) error {
	var body struct {
		Type   string  `json:"type"`
		Run    string  `json:"run"`
		Status string  `json:"status"`
		Query  string  `json:"q"`
		Limit  *int    `json:"limit"`
		Cursor *string `json:"cursor"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	typ := strings.TrimSpace(body.Type)
	run := strings.TrimSpace(body.Run)
	status := strings.TrimSpace(body.Status)
	query := strings.TrimSpace(body.Query)
	state := callerState(r.Context())
	bind := "POST /forum/api/v1/threads/search:" + state.Caller.ID + ":" + typ + ":" + run + ":" + status + ":" + query
	pg, err := s.pager().ParseBody(body.Limit, body.Cursor, bind, web.HardCeiling)
	if err != nil {
		return err
	}
	return s.queryThreads(w, r, tx, pg, typ, run, status, query)
}

func (s *Server) queryThreads(w http.ResponseWriter, r *http.Request, tx Tx, pg web.Page, typ, run, status, query string) error {
	if typ != "" {
		if _, ok := typeStatuses[typ]; !ok {
			return web.InvalidField("?type", "Unknown thread type.")
		}
	}
	if run != "" && !isUUID(run) {
		return web.InvalidField("?run", "Run id must be a UUID.")
	}
	if utf8.RuneCountInString(query) > 200 {
		return web.InvalidField("?q", "Search text must be at most 200 characters.")
	}
	f := ThreadFilter{
		Type:   typ,
		RunID:  run,
		Status: status,
		Query:  query,
		Limit:  pg.Limit + 1,
	}
	if len(pg.After) == 2 {
		t, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil || !isUUID(pg.After[1]) {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		f.AfterTime, f.AfterID = &t, pg.After[1]
	}

	rows, err := tx.ListThreads(r.Context(), f)
	if err != nil {
		return err
	}
	page := web.Finish(s.pager(), pg, rows, func(it ThreadRecord) []string {
		return []string{it.LastActivityAt.UTC().Format(time.RFC3339Nano), it.ID}
	})
	names := s.resolveNames(r.Context(), tx, threadUserIDs(page.Items))
	items := make([]ThreadView, 0, len(page.Items))
	for _, it := range page.Items {
		it.AuthorName = names[it.AuthorID]
		if it.AssigneeID != nil {
			if n, ok := names[*it.AssigneeID]; ok {
				cp := n
				it.AssigneeName = &cp
			}
		}
		items = append(items, it.view())
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[ThreadView]{Items: items, NextCursor: page.NextCursor})
}

func (s *Server) patchThread(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var patch struct {
		Title *string `json:"title"`
		Body  *string `json:"body"`
	}
	if err := readPatchJSON(r, &patch); err != nil {
		return err
	}
	if patch.Title == nil && patch.Body == nil {
		return web.InvalidField("", "Give title or body to update.")
	}
	var errs []web.FieldError
	if patch.Title != nil {
		t := strings.TrimSpace(*patch.Title)
		if n := utf8.RuneCountInString(t); n < 1 || n > 200 {
			errs = append(errs, web.FieldError{Pointer: "/title", Message: "Title must have 1 to 200 characters."})
		}
		patch.Title = &t
	}
	if patch.Body != nil {
		b := strings.TrimSpace(*patch.Body)
		if n := utf8.RuneCountInString(b); n < 1 || n > 10000 {
			errs = append(errs, web.FieldError{Pointer: "/body", Message: "Body must have 1 to 10000 characters."})
		}
		patch.Body = &b
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	cur, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	state := callerState(r.Context())
	if cur.Type != "discussion" || cur.Status != "open" || cur.AuthorID != state.Caller.ID {
		return web.Problem(web.Forbidden, "Only the author may edit an open discussion.")
	}
	updated, err := tx.UpdateThread(r.Context(), cur.ID, patch.Title, patch.Body)
	if err != nil {
		return err
	}
	s.hydrateThreadNames(r.Context(), tx, &updated)
	w.Header().Set("ETag", web.ETag(updated.ID, updated.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, updated.view())
}

func (s *Server) setThreadStatus(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var body struct {
		Status     string  `json:"status"`
		Resolution *string `json:"resolution"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.Status = strings.TrimSpace(body.Status)
	if body.Resolution != nil {
		res := strings.TrimSpace(*body.Resolution)
		if res == "" {
			body.Resolution = nil
		} else {
			if utf8.RuneCountInString(res) > 10000 {
				return web.InvalidField("/resolution", "Resolution must be at most 10000 characters.")
			}
			body.Resolution = &res
		}
	}

	cur, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if !typeStatuses[cur.Type][body.Status] {
		return web.InvalidField("/status", "Status is not allowed for this thread type.")
	}
	if cur.Status == "removed" && body.Status != "removed" {
		return web.Problem(web.InvalidTransition, "A removed thread stays removed.")
	}
	if (body.Status == "resolved" || body.Status == "dismissed") && body.Resolution == nil && cur.Resolution == nil {
		return web.InvalidField("/resolution", "A resolution is required when marking a thread resolved or dismissed.")
	}

	state := callerState(r.Context())
	handler := isHandler(state.Grants, cur.Type, cur.Audience, scopeFor(cur.RunID, cur.CourseID, cur.OrgID))
	if !handler {
		canWithdraw := cur.AuthorID == state.Caller.ID &&
			body.Status == "withdrawn" &&
			cur.Type != "discussion" && cur.Type != "staff_note" &&
			(cur.Status == "open" || cur.Status == "in_progress")
		if !canWithdraw {
			return web.Problem(web.Forbidden, "Only a handler may change the thread status.")
		}
	}

	updated, err := tx.SetThreadStatus(r.Context(), cur.ID, body.Status, body.Resolution)
	if err != nil {
		return err
	}
	s.hydrateThreadNames(r.Context(), tx, &updated)
	w.Header().Set("ETag", web.ETag(updated.ID, updated.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, updated.view())
}

func (s *Server) assignThread(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var body struct {
		Assignee *string `json:"assignee"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if body.Assignee != nil {
		a := strings.TrimSpace(*body.Assignee)
		if a == "" {
			body.Assignee = nil
		} else if !isUUID(a) {
			return web.InvalidField("/assignee", "Assignee must be a UUID or null.")
		} else {
			body.Assignee = &a
		}
	}

	cur, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	state := callerState(r.Context())
	if !isHandler(state.Grants, cur.Type, cur.Audience, scopeFor(cur.RunID, cur.CourseID, cur.OrgID)) {
		return web.Problem(web.Forbidden, "Only a handler may assign a thread.")
	}
	updated, err := tx.AssignThread(r.Context(), cur.ID, body.Assignee)
	if err != nil {
		return err
	}
	s.hydrateThreadNames(r.Context(), tx, &updated)
	w.Header().Set("ETag", web.ETag(updated.ID, updated.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, updated.view())
}

func (s *Server) setParticipants(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var body struct {
		Users []string `json:"users"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	seen := map[string]bool{}
	clean := make([]string, 0, len(body.Users))
	for _, u := range body.Users {
		u = strings.ToLower(strings.TrimSpace(u))
		if !isUUID(u) {
			return web.InvalidField("/users", "Every participant must be a valid UUID.")
		}
		if !seen[u] {
			seen[u] = true
			clean = append(clean, u)
		}
	}
	if len(clean) > 10 {
		return web.InvalidField("/users", "At most 10 participants are allowed.")
	}

	cur, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	state := callerState(r.Context())
	if !isHandler(state.Grants, cur.Type, cur.Audience, scopeFor(cur.RunID, cur.CourseID, cur.OrgID)) {
		return web.Problem(web.Forbidden, "Only a handler may change thread participants.")
	}
	updated, err := tx.SetParticipants(r.Context(), cur.ID, clean)
	if err != nil {
		return err
	}
	s.hydrateThreadNames(r.Context(), tx, &updated)
	w.Header().Set("ETag", web.ETag(updated.ID, updated.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, updated.view())
}

func (s *Server) threadEvents(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	th, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return err
	}
	state := callerState(r.Context())
	if !isHandler(state.Grants, th.Type, th.Audience, scopeFor(th.RunID, th.CourseID, th.OrgID)) {
		return web.Problem(web.Forbidden, "Only a handler may read thread events.")
	}
	bind := "GET /forum/api/v1/threads/" + th.ID + "/events:" + state.Caller.ID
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
	rows, err := tx.ListEvents(r.Context(), th.ID, f)
	if err != nil {
		return err
	}
	page := web.Finish(s.pager(), pg, rows, func(e EventRecord) []string {
		return []string{e.At.UTC().Format(time.RFC3339Nano), e.ID}
	})
	var ids []string
	for _, e := range page.Items {
		if e.ActorID != nil {
			ids = append(ids, *e.ActorID)
		}
	}
	names := s.resolveNames(r.Context(), tx, ids)
	items := make([]EventView, 0, len(page.Items))
	for _, e := range page.Items {
		if e.ActorID != nil {
			if n, ok := names[*e.ActorID]; ok {
				cp := n
				e.ActorName = &cp
			}
		}
		items = append(items, e.view())
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[EventView]{Items: items, NextCursor: page.NextCursor})
}

func (s *Server) eraseUser(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		User string `json:"user"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	body.User = strings.ToLower(strings.TrimSpace(body.User))
	if !isUUID(body.User) {
		return web.InvalidField("/user", "User id must be a UUID.")
	}
	if err := s.store().EraseUser(r.Context(), body.User); err != nil {
		return mapDBError(err)
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func threadUserIDs(items []ThreadRecord) []string {
	ids := make([]string, 0, len(items)*2)
	for _, it := range items {
		ids = append(ids, it.AuthorID)
		if it.AssigneeID != nil {
			ids = append(ids, *it.AssigneeID)
		}
	}
	return ids
}

func (s *Server) hydrateThreadNames(ctx context.Context, tx Tx, target *ThreadRecord) {
	names := s.resolveNames(ctx, tx, threadUserIDs([]ThreadRecord{*target}))
	target.AuthorName = names[target.AuthorID]
	if target.AssigneeID != nil {
		if n, ok := names[*target.AssigneeID]; ok {
			cp := n
			target.AssigneeName = &cp
		}
	}
}

func (s *Server) resolveNames(ctx context.Context, tx Tx, rawIDs []string) map[string]string {
	seen := map[string]bool{}
	ids := make([]string, 0, len(rawIDs))
	for _, id := range rawIDs {
		id = strings.ToLower(strings.TrimSpace(id))
		if !isUUID(id) || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return map[string]string{}
	}
	names, err := tx.GetUserNames(ctx, ids)
	if err != nil {
		s.logger().WarnContext(ctx, "forum_user name lookup failed", "request_id", web.RequestID(ctx), "err", err)
		names = map[string]string{}
	}
	missing := make([]string, 0)
	for _, id := range ids {
		if _, ok := names[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 && s.Core != nil {
		fetched, err := s.Core.LookupNames(ctx, missing)
		if err != nil {
			s.logger().WarnContext(ctx, "core name lookup failed", "request_id", web.RequestID(ctx), "err", err)
		} else {
			for _, u := range fetched {
				if u.ID != "" && u.DisplayName != "" {
					names[strings.ToLower(u.ID)] = u.DisplayName
				}
			}
		}
	}
	return names
}
