package forum

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/web"
)

type createThreadRequest struct {
	Type         string   `json:"type"`
	Run          string   `json:"run"`
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	Reason       string   `json:"reason"`
	InfractionID string   `json:"infraction_id"`
	Audience     []string `json:"audience"`
	Subject      *struct {
		Type string `json:"type"`
		Ref  string `json:"ref"`
	} `json:"subject"`
	Target *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"target"`
}

// TimeRange accepts ISO 8601 / RFC3339 lower and upper bounds in POST /threads/search.
type TimeRange struct {
	From *string `json:"from"`
	To   *string `json:"to"`
}

// StatusFilter accepts either a JSON string ("open") or {"in": ["open","in_progress"]}
// or a JSON array (["open","in_progress"]) in POST /threads/search.
type StatusFilter []string

func (sf *StatusFilter) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*sf = nil
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var single string
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		if s := strings.TrimSpace(single); s != "" {
			*sf = StatusFilter{s}
		}
		return nil
	}
	if strings.HasPrefix(trimmed, `[`) {
		var list []string
		if err := json.Unmarshal(data, &list); err != nil {
			return err
		}
		*sf = cleanStatusList(list)
		return nil
	}
	var obj struct {
		In []string `json:"in"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*sf = cleanStatusList(obj.In)
	return nil
}

func cleanStatusList(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

var (
	validSubjectTypes = map[string]bool{
		"run": true, "item": true, "course": true, "user": true, "enrolment": true,
	}
	validReasons = map[string]bool{
		"abuse": true, "copyright": true, "privacy": true, "other": true,
	}
	validSorts = map[string]bool{
		"": true, "-last_activity_at": true, "due_at": true, "-created_at": true,
	}
	typeStatuses = map[string]map[string]bool{
		"discussion":     {"open": true, "locked": true, "hidden": true, "removed": true},
		"post_report":    {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"content_report": {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"grievance":      {"open": true, "in_progress": true, "resolved": true, "dismissed": true, "withdrawn": true},
		"staff_note":     {"open": true, "closed": true},
	}
)

func threadViewForCaller(th ThreadRecord, state requestState) ThreadView {
	v := th.view()
	uid := state.Caller.ID
	mine := th.AuthorID == uid
	scope := scopeFor(th.RunID, th.CourseID, th.OrgID)
	handler := isThreadHandler(state.Grants, uid, th)
	live := th.Status == "open" || th.Status == "in_progress"
	if state.Caller.Suspended {
		isOwnGrv := th.Type == "grievance" && mine
		v.Can = &ThreadCan{
			Reply:    isOwnGrv && live,
			Edit:     false,
			Withdraw: isOwnGrv && live,
			Handle:   false,
		}
		return v
	}
	var canReply bool
	if live {
		switch th.Type {
		case "discussion":
			canReply = allowed(state.Grants, "post.create", scope) || allowed(state.Grants, "post.moderate", scope)
		case "staff_note":
			inAud := false
			for _, a := range th.Audience {
				if a == uid {
					inAud = true
					break
				}
			}
			canReply = (mine || inAud) && isStaff(state.Grants, scope)
		default:
			canReply = true
		}
	}
	canEdit := false
	if mine && th.Status == "open" {
		switch th.Type {
		case "discussion":
			canEdit = allowed(state.Grants, "post.create", scope)
		case "staff_note":
			canEdit = isStaff(state.Grants, scope) && time.Since(th.CreatedAt) < 5*time.Minute
		}
	}
	canWithdraw := mine && live && (th.Type == "post_report" || th.Type == "content_report" || th.Type == "grievance")
	v.Can = &ThreadCan{
		Reply:    canReply,
		Edit:     canEdit,
		Withdraw: canWithdraw,
		Handle:   handler,
	}
	return v
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request, db inTx) error {
	var req createThreadRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Type = strings.TrimSpace(req.Type)
	req.Run = strings.TrimSpace(req.Run)
	req.Title = strings.TrimSpace(req.Title)
	req.Body = strings.TrimSpace(req.Body)
	req.Reason = strings.TrimSpace(req.Reason)
	req.InfractionID = strings.ToLower(strings.TrimSpace(req.InfractionID))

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

	var reasonPtr *string
	if req.Type == "post_report" {
		if !validReasons[req.Reason] {
			errs = append(errs, web.FieldError{Pointer: "/reason", Message: "Reason must be abuse, copyright, privacy, or other."})
		} else {
			reasonPtr = &req.Reason
		}
	} else if req.Reason != "" {
		errs = append(errs, web.FieldError{Pointer: "/reason", Message: "Reason is only allowed for post reports."})
	}

	var infractionPtr *string
	if req.InfractionID != "" {
		if req.Type != "grievance" {
			errs = append(errs, web.FieldError{Pointer: "/infraction_id", Message: "Only grievances can appeal an infraction."})
		} else if !isUUID(req.InfractionID) {
			errs = append(errs, web.FieldError{Pointer: "/infraction_id", Message: "Infraction id must be a UUID."})
		} else {
			infractionPtr = &req.InfractionID
		}
	}

	cleanAudience := []string{}
	if req.Type == "staff_note" {
		seen := map[string]bool{}
		for _, raw := range req.Audience {
			id := strings.ToLower(strings.TrimSpace(raw))
			if !isUUID(id) {
				errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Every audience member must be a valid UUID."})
				break
			}
			if !seen[id] {
				seen[id] = true
				cleanAudience = append(cleanAudience, id)
			}
		}
		if len(cleanAudience) < 1 || len(cleanAudience) > 50 {
			errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Audience must contain 1 to 50 user UUIDs."})
		}
	} else if len(req.Audience) > 0 {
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
		if st == "user" && !isUUID(sr) {
			errs = append(errs, web.FieldError{Pointer: "/subject/ref", Message: "User subject ref must be a UUID."})
		}
		if req.Type == "staff_note" && st == "user" {
			srLower := strings.ToLower(sr)
			for _, id := range cleanAudience {
				if id == srLower {
					errs = append(errs, web.FieldError{Pointer: "/audience", Message: "The person a note is about cannot be picked as a reader."})
					break
				}
			}
			sr = srLower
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
		found, err := s.findRun(r.Context(), req.Run)
		if err != nil {
			return err
		}
		scope = found
		runID, courseID, orgID = &scope.Run.ID, &scope.Course.ID, &scope.Org.ID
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
		if !allowed(state.Grants, "note.create", scope) {
			return web.Problem(web.Forbidden, "You may not create a staff note at this scope.")
		}
	}

	var out ThreadRecord
	var names map[string]string
	if err := db(func(tx Tx) error {
		if err := tx.UpsertUser(r.Context(), state.Caller.ID, state.Caller.DisplayName); err != nil {
			return err
		}
		var err error
		out, err = tx.CreateThread(r.Context(), NewThread{
			Type:           req.Type,
			RunID:          runID,
			CourseID:       courseID,
			OrgID:          orgID,
			SubjectType:    subjectType,
			SubjectRef:     subjectRef,
			Reason:         reasonPtr,
			TargetThreadID: targetThread,
			TargetReplyID:  targetReply,
			InfractionID:   infractionPtr,
			Audience:       cleanAudience,
			AuthorID:       state.Caller.ID,
			Title:          req.Title,
			Body:           req.Body,
		})
		if err != nil {
			return err
		}
		if out.Type == "post_report" {
			if rp, rerr := tx.GetReportedPost(r.Context(), out.ID); rerr == nil {
				out.ReportedPost = rp
			}
		}
		names = s.storedNames(r.Context(), tx, threadUserIDs([]ThreadRecord{out}))
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	populateThreadNames(&out, names)
	if out.AuthorName == "" {
		out.AuthorName = state.Caller.DisplayName
	}
	view := threadViewForCaller(out, state)
	if out.Type == "staff_note" && scope != nil {
		view.Warnings = s.audienceWarnings(r.Context(), cleanAudience, scope)
	}

	w.Header().Set("Location", "/forum/api/v1/threads/"+out.ID)
	w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, view)
}

func (s *Server) audienceWarnings(ctx context.Context, audience []string, scope *RunScope) []string {
	if scope == nil || len(audience) == 0 {
		return nil
	}
	hl, ok := s.Core.(interface {
		PermissionHolders(ctx context.Context, permission string, runID, courseID, orgID *string) ([]string, error)
	})
	if !ok {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed bool
		active = map[string]bool{}
	)
	for _, perm := range staffPermissions {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			holders, err := hl.PermissionHolders(wctx, p, &scope.Run.ID, &scope.Course.ID, &scope.Org.ID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed = true
				return
			}
			for _, id := range holders {
				active[strings.ToLower(id)] = true
			}
		}(perm)
	}
	wg.Wait()
	if failed {
		s.logger().WarnContext(ctx, "staff_note audience warning lookup skipped due to Core error", "request_id", web.RequestID(ctx))
		return nil
	}
	var warnings []string
	for _, id := range audience {
		if !active[id] {
			warnings = append(warnings, fmt.Sprintf("user %s holds no staff permission at this run and will not be able to read this note", id))
		}
	}
	return warnings
}

func scopeFor(runID, courseID, orgID *string) *RunScope {
	if runID == nil || courseID == nil || orgID == nil {
		return nil
	}
	scope := &RunScope{}
	scope.Run.ID, scope.Course.ID, scope.Org.ID = *runID, *courseID, *orgID
	return scope
}

// oneThread answers with the thread that fn reads or changes.
func (s *Server) oneThread(fn func(r *http.Request, tx Tx, out *ThreadRecord) error) userHandler {
	return func(w http.ResponseWriter, r *http.Request, db inTx) error {
		var out ThreadRecord
		var names map[string]string
		if err := db(func(tx Tx) error {
			if err := fn(r, tx, &out); err != nil {
				return err
			}
			names = s.storedNames(r.Context(), tx, threadUserIDs([]ThreadRecord{out}))
			return nil
		}); err != nil {
			return err
		}
		s.askNames(r.Context(), names)
		populateThreadNames(&out, names)
		w.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, threadViewForCaller(out, callerState(r.Context())))
	}
}

func (s *Server) getThread(r *http.Request, tx Tx, out *ThreadRecord) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var err error
	if *out, err = tx.GetThread(r.Context(), ident); err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended && (out.Type != "grievance" || out.AuthorID != state.Caller.ID) {
		return web.Problem(web.UserSuspended, "Suspended users may only view their own grievances.")
	}
	if out.Type == "post_report" {
		if rp, rerr := tx.GetReportedPost(r.Context(), out.ID); rerr == nil {
			out.ReportedPost = rp
		}
	}
	return nil
}

func parseOptTime(raw, field string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, web.InvalidField(field, "Must be an RFC 3339 timestamp.")
		}
	}
	return &t, nil
}

func parseTimeRange(tr *TimeRange, field string) (from, to *time.Time, err error) {
	if tr == nil {
		return nil, nil, nil
	}
	if tr.From != nil {
		from, err = parseOptTime(*tr.From, field+"/from")
		if err != nil {
			return nil, nil, err
		}
	}
	if tr.To != nil {
		to, err = parseOptTime(*tr.To, field+"/to")
		if err != nil {
			return nil, nil, err
		}
	}
	return from, to, nil
}

type threadQueryInput struct {
	Type             string
	Run              string
	Course           string
	Org              string
	Statuses         []string
	Author           string
	Assignee         string
	Query            string
	Mine             bool
	AssignedToMe     bool
	Overdue          bool
	CreatedFrom      *time.Time
	CreatedTo        *time.Time
	DueFrom          *time.Time
	DueTo            *time.Time
	LastActivityFrom *time.Time
	LastActivityTo   *time.Time
	Sort             string
}

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request, db inTx) error {
	q := r.URL.Query()
	typ := strings.TrimSpace(q.Get("type"))
	run := strings.TrimSpace(q.Get("run"))
	course := strings.TrimSpace(q.Get("course"))
	org := strings.TrimSpace(q.Get("org"))
	author := strings.TrimSpace(q.Get("author"))
	assignee := strings.TrimSpace(q.Get("assignee"))
	query := strings.TrimSpace(q.Get("q"))
	sortBy := strings.TrimSpace(q.Get("sort"))
	var statuses []string
	if raw := strings.TrimSpace(q.Get("status")); raw != "" {
		statuses = cleanStatusList(strings.Split(raw, ","))
	}
	mine := q.Get("mine") == "1" || strings.EqualFold(q.Get("mine"), "true")
	assignedToMe := q.Get("assigned_to_me") == "1" || strings.EqualFold(q.Get("assigned_to_me"), "true")
	overdue := q.Get("overdue") == "1" || strings.EqualFold(q.Get("overdue"), "true")

	cf, err := parseOptTime(q.Get("created_from"), "?created_from")
	if err != nil {
		return err
	}
	ct, err := parseOptTime(q.Get("created_to"), "?created_to")
	if err != nil {
		return err
	}
	df, err := parseOptTime(q.Get("due_from"), "?due_from")
	if err != nil {
		return err
	}
	dt, err := parseOptTime(q.Get("due_to"), "?due_to")
	if err != nil {
		return err
	}
	lf, err := parseOptTime(q.Get("last_activity_from"), "?last_activity_from")
	if err != nil {
		return err
	}
	lt, err := parseOptTime(q.Get("last_activity_to"), "?last_activity_to")
	if err != nil {
		return err
	}

	state := callerState(r.Context())
	bind := fmt.Sprintf("GET /forum/api/v1/threads:%s:%s:%s:%s:%s:%s:%s:%s:%s:%s:%t:%t:%t",
		state.Caller.ID, typ, run, course, org, strings.Join(statuses, ","), author, assignee, query, sortBy, mine, assignedToMe, overdue)
	pg, err := s.pager().Parse(r, bind, web.HardCeiling)
	if err != nil {
		return err
	}
	return s.queryThreads(w, r, db, pg, threadQueryInput{
		Type: typ, Run: run, Course: course, Org: org, Statuses: statuses,
		Author: author, Assignee: assignee, Query: query,
		Mine: mine, AssignedToMe: assignedToMe, Overdue: overdue,
		CreatedFrom: cf, CreatedTo: ct, DueFrom: df, DueTo: dt,
		LastActivityFrom: lf, LastActivityTo: lt, Sort: sortBy,
	})
}

func (s *Server) searchThreads(w http.ResponseWriter, r *http.Request, db inTx) error {
	var body struct {
		Type           string       `json:"type"`
		Run            string       `json:"run"`
		Course         string       `json:"course"`
		Org            string       `json:"org"`
		Status         StatusFilter `json:"status"`
		Author         string       `json:"author"`
		Assignee       string       `json:"assignee"`
		Query          string       `json:"q"`
		Mine           bool         `json:"mine"`
		AssignedToMe   bool         `json:"assigned_to_me"`
		Overdue        bool         `json:"overdue"`
		CreatedAt      *TimeRange   `json:"created_at"`
		DueAt          *TimeRange   `json:"due_at"`
		LastActivityAt *TimeRange   `json:"last_activity_at"`
		Sort           string       `json:"sort"`
		Limit          *int         `json:"limit"`
		Cursor         *string      `json:"cursor"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	typ := strings.TrimSpace(body.Type)
	run := strings.TrimSpace(body.Run)
	course := strings.TrimSpace(body.Course)
	org := strings.TrimSpace(body.Org)
	author := strings.TrimSpace(body.Author)
	assignee := strings.TrimSpace(body.Assignee)
	query := strings.TrimSpace(body.Query)
	sortBy := strings.TrimSpace(body.Sort)

	cf, ct, err := parseTimeRange(body.CreatedAt, "/created_at")
	if err != nil {
		return err
	}
	df, dt, err := parseTimeRange(body.DueAt, "/due_at")
	if err != nil {
		return err
	}
	lf, lt, err := parseTimeRange(body.LastActivityAt, "/last_activity_at")
	if err != nil {
		return err
	}

	state := callerState(r.Context())
	bind := fmt.Sprintf("POST /forum/api/v1/threads/search:%s:%s:%s:%s:%s:%s:%s:%s:%s:%s:%t:%t:%t",
		state.Caller.ID, typ, run, course, org, strings.Join(body.Status, ","), author, assignee, query, sortBy, body.Mine, body.AssignedToMe, body.Overdue)
	pg, err := s.pager().ParseBody(body.Limit, body.Cursor, bind, web.HardCeiling)
	if err != nil {
		return err
	}
	return s.queryThreads(w, r, db, pg, threadQueryInput{
		Type: typ, Run: run, Course: course, Org: org, Statuses: body.Status,
		Author: author, Assignee: assignee, Query: query,
		Mine: body.Mine, AssignedToMe: body.AssignedToMe, Overdue: body.Overdue,
		CreatedFrom: cf, CreatedTo: ct, DueFrom: df, DueTo: dt,
		LastActivityFrom: lf, LastActivityTo: lt, Sort: sortBy,
	})
}

func (s *Server) queryThreads(w http.ResponseWriter, r *http.Request, db inTx, pg web.Page, in threadQueryInput) error {
	state := callerState(r.Context())
	if state.Caller.Suspended {
		ownGrievancesOnly := in.Type == "grievance" && (in.Mine || strings.EqualFold(in.Author, "me") || strings.EqualFold(in.Author, state.Caller.ID))
		if !ownGrievancesOnly {
			return web.Problem(web.UserSuspended, "Suspended users may only list their own grievances.")
		}
	}
	if in.Type != "" {
		if _, ok := typeStatuses[in.Type]; !ok {
			return web.InvalidField("?type", "Unknown thread type.")
		}
	}
	if !validSorts[in.Sort] {
		return web.InvalidField("?sort", "Sort must be -last_activity_at, due_at, or -created_at.")
	}
	if in.Run != "" && !isUUID(in.Run) {
		found, err := s.findRun(r.Context(), in.Run)
		if err != nil {
			return err
		}
		in.Run = found.Run.ID
	}
	if in.Course != "" && !isUUID(in.Course) {
		return web.InvalidField("?course", "Course id must be a UUID.")
	}
	if in.Org != "" && !isUUID(in.Org) {
		return web.InvalidField("?org", "Org id must be a UUID.")
	}
	authorID := ""
	switch strings.ToLower(in.Author) {
	case "":
	case "me":
		authorID = state.Caller.ID
	default:
		if !isUUID(in.Author) {
			return web.InvalidField("?author", "Author must be a UUID or 'me'.")
		}
		authorID = strings.ToLower(in.Author)
	}
	assigneeID := ""
	unassigned := false
	switch strings.ToLower(in.Assignee) {
	case "":
	case "me":
		assigneeID = state.Caller.ID
	case "unassigned", "none", "null":
		unassigned = true
	default:
		if !isUUID(in.Assignee) {
			return web.InvalidField("?assignee", "Assignee must be a UUID, 'me', or 'unassigned'.")
		}
		assigneeID = strings.ToLower(in.Assignee)
	}
	if utf8.RuneCountInString(in.Query) > 200 {
		return web.InvalidField("?q", "Search text must be at most 200 characters.")
	}
	narrow, visibleRuns := narrowRunsForCaller(state.Grants)
	f := ThreadFilter{
		Type:             in.Type,
		RunID:            strings.ToLower(in.Run),
		CourseID:         strings.ToLower(in.Course),
		OrgID:            strings.ToLower(in.Org),
		Statuses:         in.Statuses,
		AuthorID:         authorID,
		AssigneeID:       assigneeID,
		Unassigned:       unassigned,
		Query:            in.Query,
		Mine:             in.Mine,
		AssignedToMe:     in.AssignedToMe,
		Overdue:          in.Overdue,
		CreatedFrom:      in.CreatedFrom,
		CreatedTo:        in.CreatedTo,
		DueFrom:          in.DueFrom,
		DueTo:            in.DueTo,
		LastActivityFrom: in.LastActivityFrom,
		LastActivityTo:   in.LastActivityTo,
		Sort:             in.Sort,
		CallerID:         state.Caller.ID,
		NarrowRuns:       narrow,
		VisibleRunIDs:    visibleRuns,
		Limit:            pg.Limit + 1,
	}
	if len(pg.After) == 2 {
		t, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil || !isUUID(pg.After[1]) {
			return web.InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
		}
		f.AfterTime, f.AfterID = &t, pg.After[1]
	}

	var page web.List[ThreadRecord]
	var names map[string]string
	if err := db(func(tx Tx) error {
		rows, err := tx.ListThreads(r.Context(), f)
		if err != nil {
			return err
		}
		page = web.Finish(s.pager(), pg, rows, func(it ThreadRecord) []string {
			switch f.Sort {
			case "due_at":
				if it.DueAt != nil {
					return []string{it.DueAt.UTC().Format(time.RFC3339Nano), it.ID}
				}
				return []string{"", it.ID}
			case "-created_at":
				return []string{it.CreatedAt.UTC().Format(time.RFC3339Nano), it.ID}
			default:
				return []string{it.LastActivityAt.UTC().Format(time.RFC3339Nano), it.ID}
			}
		})
		names = s.storedNames(r.Context(), tx, threadUserIDs(page.Items))
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	items := make([]ThreadView, 0, len(page.Items))
	for _, it := range page.Items {
		populateThreadNames(&it, names)
		items = append(items, threadViewForCaller(it, state))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[ThreadView]{Items: items, NextCursor: page.NextCursor})
}

func (s *Server) patchThread(r *http.Request, tx Tx, out *ThreadRecord) error {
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

	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not edit threads.")
	}
	cur, locked, err := lockedThread(r.Context(), tx, ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if (cur.Type != "discussion" && cur.Type != "staff_note") || cur.Status != "open" || cur.AuthorID != state.Caller.ID {
		return web.Problem(web.Forbidden, "Only the author may edit an open discussion or staff note.")
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.UpdateThread(r.Context(), cur.ID, patch.Title, patch.Body)
	return err
}

func (s *Server) setThreadStatus(r *http.Request, tx Tx, out *ThreadRecord) error {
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

	cur, locked, err := lockedThread(r.Context(), tx, ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		canWithdrawGrievance := cur.Type == "grievance" &&
			body.Status == "withdrawn" &&
			cur.AuthorID == state.Caller.ID &&
			(cur.Status == "open" || cur.Status == "in_progress")
		if !canWithdrawGrievance {
			return web.Problem(web.UserSuspended, "Suspended users may only withdraw their own grievances.")
		}
	}
	if !typeStatuses[cur.Type][body.Status] {
		return web.InvalidField("/status", "Status is not allowed for this thread type.")
	}
	if cur.Status == "removed" && body.Status != "removed" {
		return web.Problem(web.InvalidTransition, "A removed thread stays removed.")
	}
	if body.Status == "resolved" || body.Status == "dismissed" {
		if body.Resolution == nil {
			return web.InvalidField("/resolution", "A resolution is required when marking a thread resolved or dismissed.")
		}
	} else {
		body.Resolution = nil
	}

	handler := isThreadHandler(state.Grants, state.Caller.ID, cur)
	if body.Status == "withdrawn" {
		if cur.AuthorID != state.Caller.ID || cur.Type == "discussion" || cur.Type == "staff_note" || (cur.Status != "open" && cur.Status != "in_progress") {
			return web.Problem(web.Forbidden, "Only the author may withdraw an open report or grievance.")
		}
	} else if !handler {
		return web.Problem(web.Forbidden, "Only a handler may change the thread status.")
	}

	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.SetThreadStatus(r.Context(), cur.ID, body.Status, body.Resolution)
	return err
}

func (s *Server) assignThread(r *http.Request, tx Tx, out *ThreadRecord) error {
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
		a := strings.ToLower(strings.TrimSpace(*body.Assignee))
		if a == "" {
			body.Assignee = nil
		} else if !isUUID(a) {
			return web.InvalidField("/assignee", "Assignee must be a UUID or null.")
		} else {
			body.Assignee = &a
		}
	}

	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not assign threads.")
	}
	cur, locked, err := lockedThread(r.Context(), tx, ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if cur.Type == "discussion" || cur.Type == "staff_note" {
		return web.InvalidField("/assignee", "Discussions and staff notes cannot be assigned.")
	}
	if !isThreadHandler(state.Grants, state.Caller.ID, cur) {
		return web.Problem(web.Forbidden, "Only a handler may assign a thread.")
	}
	if body.Assignee != nil {
		if (cur.Type == "post_report" || cur.Type == "grievance") && *body.Assignee == cur.AuthorID {
			return web.InvalidField("/assignee", "The person who filed this thread cannot be assigned to it.")
		}
		if cur.ExcludedID != nil && *body.Assignee == *cur.ExcludedID {
			return web.InvalidField("/assignee", "This person cannot be assigned to this thread.")
		}
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.AssignThread(r.Context(), cur.ID, body.Assignee)
	return err
}

func (s *Server) setParticipants(r *http.Request, tx Tx, out *ThreadRecord) error {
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

	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not change participants.")
	}
	cur, locked, err := lockedThread(r.Context(), tx, ident)
	if err != nil {
		return err
	}
	if err := web.CheckIfMatch(r, web.ETag(cur.ID, cur.UpdatedAt)); err != nil {
		return err
	}
	if cur.Type == "discussion" || cur.Type == "staff_note" {
		return web.InvalidField("/users", "Discussions and staff notes cannot have participants.")
	}
	if !isThreadHandler(state.Grants, state.Caller.ID, cur) {
		return web.Problem(web.Forbidden, "Only a handler may change thread participants.")
	}
	if cur.ExcludedID != nil {
		for _, u := range clean {
			if u == *cur.ExcludedID {
				return web.InvalidField("/users", "This person cannot be invited to this thread.")
			}
		}
	}
	if !locked {
		return pgx.ErrNoRows
	}
	*out, err = tx.SetParticipants(r.Context(), cur.ID, clean)
	return err
}

func eventDetailUUIDs(detail json.RawMessage) []string {
	if len(detail) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(detail, &m); err != nil {
		return nil
	}
	var ids []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if isUUID(x) {
				ids = append(ids, strings.ToLower(x))
			}
		case []any:
			for _, it := range x {
				walk(it)
			}
		}
	}
	if v, ok := m["from"]; ok {
		walk(v)
	}
	if v, ok := m["to"]; ok {
		walk(v)
	}
	return ids
}

func (s *Server) threadEvents(w http.ResponseWriter, r *http.Request, db inTx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		return web.Problem(web.UserSuspended, "Suspended users may not read thread events.")
	}
	var page web.List[EventRecord]
	var detailIDs [][]string
	var names map[string]string
	if err := db(func(tx Tx) error {
		th, err := tx.GetThread(r.Context(), ident)
		if err != nil {
			return err
		}
		if !isThreadHandler(state.Grants, state.Caller.ID, th) {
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
		page = web.Finish(s.pager(), pg, rows, func(e EventRecord) []string {
			return []string{e.At.UTC().Format(time.RFC3339Nano), e.ID}
		})
		var ids []string
		detailIDs = make([][]string, len(page.Items))
		for i, e := range page.Items {
			if e.ActorID != nil {
				ids = append(ids, *e.ActorID)
			}
			detailIDs[i] = eventDetailUUIDs(e.Detail)
			ids = append(ids, detailIDs[i]...)
		}
		names = s.storedNames(r.Context(), tx, ids)
		return nil
	}); err != nil {
		return err
	}
	s.askNames(r.Context(), names)
	items := make([]EventView, 0, len(page.Items))
	for i, e := range page.Items {
		if e.ActorID != nil {
			if n, ok := names[*e.ActorID]; ok {
				cp := n
				e.ActorName = &cp
			}
		}
		ev := e.view()
		if len(detailIDs[i]) > 0 {
			evNames := map[string]string{}
			for _, id := range detailIDs[i] {
				if n, ok := names[id]; ok {
					evNames[id] = n
				}
			}
			if len(evNames) > 0 {
				ev.Names = evNames
			}
		}
		items = append(items, ev)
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
		ids = append(ids, it.Audience...)
		ids = append(ids, it.Participants...)
		if it.ReportedPost != nil && it.ReportedPost.AuthorID != "" {
			ids = append(ids, it.ReportedPost.AuthorID)
		}
	}
	return ids
}

func populateThreadNames(target *ThreadRecord, names map[string]string) {
	if n, ok := names[strings.ToLower(target.AuthorID)]; ok {
		target.AuthorName = n
	}
	if target.AssigneeID != nil {
		if n, ok := names[strings.ToLower(*target.AssigneeID)]; ok {
			cp := n
			target.AssigneeName = &cp
		}
	}
	extra := map[string]string{}
	add := func(id string) {
		key := strings.ToLower(id)
		if n, ok := names[key]; ok && n != "" {
			extra[id] = n
		}
	}
	for _, id := range target.Audience {
		add(id)
	}
	for _, id := range target.Participants {
		add(id)
	}
	if target.ReportedPost != nil && target.ReportedPost.AuthorID != "" {
		if n, ok := names[strings.ToLower(target.ReportedPost.AuthorID)]; ok {
			target.ReportedPost.AuthorName = n
		}
		add(target.ReportedPost.AuthorID)
	}
	if len(extra) > 0 {
		target.Names = extra
	}
}

// storedNames reads the names that the forum has. Who it has no name for is in the
// answer with an empty one, for askNames.
func (s *Server) storedNames(ctx context.Context, tx Tx, rawIDs []string) map[string]string {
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
	for _, id := range ids {
		if _, ok := names[id]; !ok {
			names[id] = ""
		}
	}
	return names
}

// askNames asks Core for the names that storedNames did not find, after the
// transaction. Those that Core does not give either are taken out.
func (s *Server) askNames(ctx context.Context, names map[string]string) {
	var missing []string
	for id, name := range names {
		if name == "" {
			missing = append(missing, id)
			delete(names, id)
		}
	}
	if len(missing) == 0 || s.Core == nil {
		return
	}
	fetched, err := s.Core.LookupNames(ctx, missing)
	if err != nil {
		s.logger().WarnContext(ctx, "core name lookup failed", "request_id", web.RequestID(ctx), "err", err)
		return
	}
	for _, u := range fetched {
		if u.ID != "" && u.DisplayName != "" {
			names[strings.ToLower(u.ID)] = u.DisplayName
		}
	}
}
