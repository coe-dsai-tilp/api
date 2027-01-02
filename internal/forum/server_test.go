package forum

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type stubCore struct {
	callers map[string]struct {
		caller Caller
		grants []Grant
		err    error
	}
	scopes     map[string]RunScope
	hidden     map[string]bool // Runs that are not published
	scopeErr   error
	names      map[string]string
	lookupErr  error
	lookupCall int
	called     func() // Runs at each call that a handler makes
}

func (s *stubCore) note() {
	if s.called != nil {
		s.called()
	}
}

func (s *stubCore) Caller(_ context.Context, token string, _ []string) (Caller, []Grant, error) {
	v, ok := s.callers[token]
	if !ok {
		return Caller{}, nil, ErrCoreUnauthenticated
	}
	if v.err != nil {
		return Caller{}, nil, v.err
	}
	return v.caller, v.grants, nil
}

func (s *stubCore) RunScope(_ context.Context, run, _ string) (RunScope, error) {
	s.note()
	if s.scopeErr != nil {
		return RunScope{}, s.scopeErr
	}
	sc, ok := s.scopes[run]
	if !ok {
		return RunScope{}, &CoreError{Status: 404, Kind: "not-found"}
	}
	return sc, nil
}

func (s *stubCore) CheckRunVisible(_ context.Context, token, run string) error {
	s.note()
	if _, ok := s.callers[token]; !ok || s.hidden[run] {
		return &CoreError{Status: 404, Kind: "not-found"}
	}
	return nil
}

func (s *stubCore) LookupNames(_ context.Context, ids []string) ([]UserName, error) {
	s.note()
	s.lookupCall++
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	var out []UserName
	for _, id := range ids {
		if n, ok := s.names[id]; ok {
			out = append(out, UserName{ID: id, DisplayName: n})
		}
	}
	return out, nil
}

func (s *stubCore) SendNotice(_ context.Context, _, _, _ string) (Notice, error) {
	return Notice{}, nil
}

type stubAttachments struct {
	deleted []string
}

func (s *stubAttachments) PresignPut(_ context.Context, key, contentType string, _ int64, _ string, ttl time.Duration) (string, time.Time, map[string]string, error) {
	return "https://storage.test/put/" + key, time.Now().Add(ttl), map[string]string{"Content-Type": contentType}, nil
}

func (s *stubAttachments) PresignGet(_ context.Context, key, filename, _ string, ttl time.Duration) (string, time.Time, error) {
	return "https://storage.test/get/" + key + "?file=" + filename, time.Now().Add(ttl), nil
}

func (s *stubAttachments) DeleteObject(_ context.Context, key string) error {
	s.deleted = append(s.deleted, key)
	return nil
}

type memStore struct {
	mu           sync.Mutex
	pingErr      error
	commitErr    error
	types        []ThreadType
	users        map[string]string
	threads      map[string]ThreadRecord
	reportedPost map[string]ReportedPostRecord
	infractions  map[string]InfractionRecord
	replies      map[string]ReplyRecord
	events       map[string][]EventRecord
	attachments  map[string]AttachmentRecord
	erased       []string
	seq          int
}

func newMemStore() *memStore {
	five := 5
	zero := 0
	return &memStore{
		types: []ThreadType{
			{Type: "discussion", Title: "Discussion", RefPrefix: "DIS", RunRequired: true, Visibility: "run_members", Statuses: []string{"open", "locked", "hidden", "removed"}},
			{Type: "post_report", Title: "Report on a post", RefPrefix: "RPT", RunRequired: true, Visibility: "private", Statuses: []string{"open", "in_progress", "resolved", "dismissed", "withdrawn"}, EditMinutes: &zero},
			{Type: "grievance", Title: "Grievance", RefPrefix: "GRV", RunRequired: false, Visibility: "private", Statuses: []string{"open", "in_progress", "resolved", "dismissed", "withdrawn"}, EditMinutes: &zero},
			{Type: "staff_note", Title: "Internal note", RefPrefix: "NOT", RunRequired: false, Visibility: "private", Statuses: []string{"open", "closed"}, EditMinutes: &five},
		},
		users:        map[string]string{},
		threads:      map[string]ThreadRecord{},
		reportedPost: map[string]ReportedPostRecord{},
		infractions:  map[string]InfractionRecord{},
		replies:      map[string]ReplyRecord{},
		events:       map[string][]EventRecord{},
		attachments:  map[string]AttachmentRecord{},
	}
}

func (m *memStore) nextUUID() string {
	m.seq++
	return fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012d", m.seq)
}

func (m *memStore) Ping(context.Context) error { return m.pingErr }

func (m *memStore) ListThreadTypes(context.Context) ([]ThreadType, error) { return m.types, nil }

func (m *memStore) WithTx(_ context.Context, userID string, grants []Grant, fn func(Tx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := fn(&memTx{m: m, uid: userID, grants: grants}); err != nil {
		return err
	}
	return m.commitErr
}

func (m *memStore) EraseUser(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.erased = append(m.erased, userID)
	m.users[userID] = "Deleted user"
	return nil
}

type memTx struct {
	m      *memStore
	uid    string
	grants []Grant
}

func (t *memTx) visible(th ThreadRecord) bool {
	if isThreadHandler(t.grants, t.uid, th) {
		return true
	}
	if th.Type == "staff_note" {
		scope := scopeFor(th.RunID, th.CourseID, th.OrgID)
		if th.SubjectType != nil && *th.SubjectType == "user" && th.SubjectRef != nil && *th.SubjectRef == t.uid {
			return false
		}
		if allowed(t.grants, "note.read", scope) {
			return true
		}
		for _, a := range th.Audience {
			if a == t.uid && isStaff(t.grants, scope) {
				return true
			}
		}
		return false
	}
	if th.AuthorID == t.uid {
		return true
	}
	for _, p := range th.Participants {
		if p == t.uid {
			return true
		}
	}
	return th.Type == "discussion" && (th.Status == "open" || th.Status == "locked") && allowed(t.grants, "post.read", scopeFor(th.RunID, th.CourseID, th.OrgID))
}

func (t *memTx) UpsertUser(_ context.Context, userID, displayName string) error {
	if t.m.users[userID] != "Deleted user" {
		t.m.users[userID] = displayName
	}
	return nil
}

func (t *memTx) GetUserNames(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if n, ok := t.m.users[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

func (t *memTx) CreateThread(_ context.Context, in NewThread) (ThreadRecord, error) {
	now := time.Now().UTC().Truncate(time.Nanosecond)
	id := t.m.nextUUID()
	prefix := map[string]string{"discussion": "DIS", "post_report": "RPT", "content_report": "CPR", "grievance": "GRV", "staff_note": "NOT"}[in.Type]
	ref := fmt.Sprintf("%s-2026-%06d", prefix, t.m.seq)
	aud := in.Audience
	if aud == nil {
		aud = []string{}
	}
	th := ThreadRecord{
		ID: id, Ref: ref, Type: in.Type,
		RunID: in.RunID, CourseID: in.CourseID, OrgID: in.OrgID,
		SubjectType: in.SubjectType, SubjectRef: in.SubjectRef,
		Reason: in.Reason, TargetThreadID: in.TargetThreadID, TargetReplyID: in.TargetReplyID,
		InfractionID: in.InfractionID, Audience: aud, AuthorID: in.AuthorID, Participants: []string{},
		Title: in.Title, Body: in.Body, Status: "open",
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now,
	}
	t.m.threads[id] = th
	actor := in.AuthorID
	t.m.events[id] = append(t.m.events[id], EventRecord{
		ID: t.m.nextUUID(), ThreadID: id, ActorID: &actor, Action: "create", Detail: json.RawMessage(`{"type":"` + in.Type + `"}`), At: now,
	})
	return th, nil
}

func (t *memTx) GetReportedPost(_ context.Context, reportID string) (*ReportedPostRecord, error) {
	th, ok := t.m.threads[reportID]
	if !ok || !isThreadHandler(t.grants, t.uid, th) {
		return nil, nil
	}
	rp, ok := t.m.reportedPost[reportID]
	if !ok {
		return nil, nil
	}
	return &rp, nil
}

func (t *memTx) GetThread(_ context.Context, ident string) (ThreadRecord, error) {
	for _, th := range t.m.threads {
		if (th.ID == ident || th.Ref == ident) && t.visible(th) {
			return th, nil
		}
	}
	return ThreadRecord{}, pgx.ErrNoRows
}

func (t *memTx) LockThread(ctx context.Context, id string) (ThreadRecord, error) {
	th, err := t.GetThread(ctx, id)
	if err == nil && th.AuthorID != t.uid && !isThreadHandler(t.grants, t.uid, th) {
		return ThreadRecord{}, pgx.ErrNoRows
	}
	return th, err
}

func (t *memTx) LockReply(ctx context.Context, id string) (ReplyRecord, error) {
	return t.GetReply(ctx, id)
}

func (t *memTx) LockInfraction(ctx context.Context, id string) (InfractionRecord, error) {
	return t.GetInfraction(ctx, id)
}

func (t *memTx) ListThreads(_ context.Context, f ThreadFilter) ([]ThreadRecord, error) {
	var out []ThreadRecord
	for _, th := range t.m.threads {
		if !t.visible(th) {
			continue
		}
		if f.Type != "" && th.Type != f.Type {
			continue
		}
		if f.RunID != "" && (th.RunID == nil || *th.RunID != f.RunID) {
			continue
		}
		if f.CourseID != "" && (th.CourseID == nil || *th.CourseID != f.CourseID) {
			continue
		}
		if f.OrgID != "" && (th.OrgID == nil || *th.OrgID != f.OrgID) {
			continue
		}
		if len(f.Statuses) > 0 {
			ok := false
			for _, s := range f.Statuses {
				if th.Status == s {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		} else if f.Status != "" && th.Status != f.Status {
			continue
		}
		if f.AuthorID != "" && th.AuthorID != f.AuthorID {
			continue
		} else if f.Mine && th.AuthorID != f.CallerID {
			continue
		}
		if f.Unassigned && th.AssigneeID != nil {
			continue
		} else if f.AssigneeID != "" && (th.AssigneeID == nil || *th.AssigneeID != f.AssigneeID) {
			continue
		} else if f.AssignedToMe && (th.AssigneeID == nil || *th.AssigneeID != f.CallerID) {
			continue
		}
		if f.Overdue && (th.ClosedAt != nil || th.DueAt == nil || !th.DueAt.Before(time.Now())) {
			continue
		}
		if f.CreatedFrom != nil && th.CreatedAt.Before(*f.CreatedFrom) {
			continue
		}
		if f.CreatedTo != nil && th.CreatedAt.After(*f.CreatedTo) {
			continue
		}
		if f.DueFrom != nil && (th.DueAt == nil || th.DueAt.Before(*f.DueFrom)) {
			continue
		}
		if f.DueTo != nil && (th.DueAt == nil || th.DueAt.After(*f.DueTo)) {
			continue
		}
		if f.LastActivityFrom != nil && th.LastActivityAt.Before(*f.LastActivityFrom) {
			continue
		}
		if f.LastActivityTo != nil && th.LastActivityAt.After(*f.LastActivityTo) {
			continue
		}
		if f.Query != "" && !strings.Contains(strings.ToLower(th.Title+" "+th.Body), strings.ToLower(f.Query)) {
			continue
		}
		if f.AfterTime != nil && f.AfterID != "" {
			if th.LastActivityAt.After(*f.AfterTime) || (th.LastActivityAt.Equal(*f.AfterTime) && th.ID >= f.AfterID) {
				continue
			}
		}
		out = append(out, th)
	}
	// Sort DESC by (LastActivityAt, ID).
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].LastActivityAt.After(out[i].LastActivityAt) || (out[j].LastActivityAt.Equal(out[i].LastActivityAt) && out[j].ID > out[i].ID) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (t *memTx) bump(th ThreadRecord) ThreadRecord {
	next := time.Now().UTC().Truncate(time.Nanosecond)
	if !next.After(th.UpdatedAt) {
		next = th.UpdatedAt.Add(time.Millisecond)
	}
	th.UpdatedAt = next
	t.m.threads[th.ID] = th
	return th
}

func (t *memTx) UpdateThread(_ context.Context, id string, title, body *string) (ThreadRecord, error) {
	th, ok := t.m.threads[id]
	if !ok {
		return ThreadRecord{}, pgx.ErrNoRows
	}
	if title != nil {
		th.Title = *title
	}
	if body != nil {
		th.Body = *body
	}
	now := time.Now().UTC()
	th.EditedAt = &now
	return t.bump(th), nil
}

func (t *memTx) SetThreadStatus(_ context.Context, id, status string, resolution *string) (ThreadRecord, error) {
	th, ok := t.m.threads[id]
	if !ok {
		return ThreadRecord{}, pgx.ErrNoRows
	}
	th.Status = status
	th.Resolution = resolution
	now := time.Now().UTC()
	if status == "resolved" || status == "dismissed" || status == "withdrawn" || status == "removed" || status == "closed" {
		th.ClosedAt = &now
	} else {
		th.ClosedAt = nil
	}
	return t.bump(th), nil
}

func (t *memTx) AssignThread(_ context.Context, id string, assignee *string) (ThreadRecord, error) {
	th, ok := t.m.threads[id]
	if !ok {
		return ThreadRecord{}, pgx.ErrNoRows
	}
	th.AssigneeID = assignee
	return t.bump(th), nil
}

func (t *memTx) SetParticipants(_ context.Context, id string, users []string) (ThreadRecord, error) {
	th, ok := t.m.threads[id]
	if !ok {
		return ThreadRecord{}, pgx.ErrNoRows
	}
	th.Participants = users
	return t.bump(th), nil
}

func (t *memTx) ListEvents(_ context.Context, threadID string, f ListFilter) ([]EventRecord, error) {
	out := append([]EventRecord(nil), t.m.events[threadID]...)
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (t *memTx) ListReplies(_ context.Context, threadID string, f ListFilter) ([]ReplyRecord, error) {
	th, ok := t.m.threads[threadID]
	if !ok || !t.visible(th) {
		return nil, nil
	}
	handler := isThreadHandler(t.grants, t.uid, th)
	var out []ReplyRecord
	for _, r := range t.m.replies {
		if r.ThreadID != threadID {
			continue
		}
		if !handler && (r.Internal || (r.Status != "visible" && r.AuthorID != t.uid)) {
			continue
		}
		out = append(out, r)
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (t *memTx) GetReply(_ context.Context, id string) (ReplyRecord, error) {
	r, ok := t.m.replies[id]
	if !ok {
		return ReplyRecord{}, pgx.ErrNoRows
	}
	th, ok := t.m.threads[r.ThreadID]
	if !ok || !t.visible(th) {
		return ReplyRecord{}, pgx.ErrNoRows
	}
	handler := isThreadHandler(t.grants, t.uid, th)
	if !handler && r.Internal {
		return ReplyRecord{}, pgx.ErrNoRows
	}
	return r, nil
}

func (t *memTx) CreateReply(_ context.Context, threadID, authorID string, internal bool, body string) (ReplyRecord, error) {
	now := time.Now().UTC().Truncate(time.Nanosecond)
	id := t.m.nextUUID()
	rep := ReplyRecord{ID: id, ThreadID: threadID, AuthorID: authorID, Internal: internal, Status: "visible", Body: body, CreatedAt: now, UpdatedAt: now}
	t.m.replies[id] = rep
	if th, ok := t.m.threads[threadID]; ok {
		th.LastActivityAt = now.Add(time.Millisecond)
		t.m.threads[threadID] = th
	}
	return rep, nil
}

func (t *memTx) UpdateReply(_ context.Context, id, body string) (ReplyRecord, error) {
	rep, ok := t.m.replies[id]
	if !ok {
		return ReplyRecord{}, pgx.ErrNoRows
	}
	rep.Body = body
	now := time.Now().UTC()
	rep.EditedAt = &now
	if !now.After(rep.UpdatedAt) {
		now = rep.UpdatedAt.Add(time.Millisecond)
	}
	rep.UpdatedAt = now
	t.m.replies[id] = rep
	return rep, nil
}

func (t *memTx) SetReplyStatus(_ context.Context, id, status string) (ReplyRecord, error) {
	rep, ok := t.m.replies[id]
	if !ok {
		return ReplyRecord{}, pgx.ErrNoRows
	}
	rep.Status = status
	next := time.Now().UTC()
	if !next.After(rep.UpdatedAt) {
		next = rep.UpdatedAt.Add(time.Millisecond)
	}
	rep.UpdatedAt = next
	t.m.replies[id] = rep
	return rep, nil
}

func (t *memTx) CreateInfraction(_ context.Context, in NewInfraction) (InfractionRecord, error) {
	now := time.Now().UTC().Truncate(time.Nanosecond)
	id := t.m.nextUUID()
	rec := InfractionRecord{
		ID: id, Ref: fmt.Sprintf("INF-2026-%06d", t.m.seq),
		UserID: in.UserID, RunID: in.RunID, CourseID: in.CourseID, OrgID: in.OrgID,
		ReportID: in.ReportID, Reason: in.Reason, Body: in.Body, RecordedBy: in.RecordedBy,
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	t.m.infractions[id] = rec
	return rec, nil
}

func (t *memTx) GetInfraction(_ context.Context, ident string) (InfractionRecord, error) {
	for _, rec := range t.m.infractions {
		if rec.ID == ident || rec.Ref == ident {
			return rec, nil
		}
	}
	return InfractionRecord{}, pgx.ErrNoRows
}

func (t *memTx) ListInfractions(_ context.Context, f InfractionFilter) ([]InfractionRecord, error) {
	var out []InfractionRecord
	for _, rec := range t.m.infractions {
		if f.UserID != "" && rec.UserID != f.UserID {
			continue
		}
		if f.RunID != "" && (rec.RunID == nil || *rec.RunID != f.RunID) {
			continue
		}
		if f.Status != "" && rec.Status != f.Status {
			continue
		}
		out = append(out, rec)
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (t *memTx) OverturnInfraction(_ context.Context, id string) (InfractionRecord, error) {
	rec, ok := t.m.infractions[id]
	if !ok {
		return InfractionRecord{}, pgx.ErrNoRows
	}
	now := time.Now().UTC()
	by := t.uid
	rec.Status = "overturned"
	rec.OverturnedBy = &by
	rec.OverturnedAt = &now
	rec.UpdatedAt = now.Add(time.Millisecond)
	t.m.infractions[id] = rec
	return rec, nil
}

func (t *memTx) CreateAttachment(_ context.Context, in NewAttachment) (AttachmentRecord, error) {
	rec := AttachmentRecord{
		ID: in.ID, ThreadID: in.ThreadID, ReplyID: in.ReplyID, UploadedBy: in.UploadedBy,
		Name: in.Name, ContentType: in.ContentType, SizeBytes: in.SizeBytes,
		StorageKey: in.StorageKey, SHA256: in.SHA256, ScanStatus: "pending", CreatedAt: time.Now().UTC(),
	}
	t.m.attachments[in.ID] = rec
	return rec, nil
}

func (t *memTx) GetAttachment(_ context.Context, id string) (AttachmentRecord, error) {
	rec, ok := t.m.attachments[id]
	if !ok {
		return AttachmentRecord{}, pgx.ErrNoRows
	}
	if _, err := t.GetThread(context.Background(), rec.ThreadID); err != nil {
		return AttachmentRecord{}, pgx.ErrNoRows
	}
	if rec.ReplyID != nil {
		if _, err := t.GetReply(context.Background(), *rec.ReplyID); err != nil {
			return AttachmentRecord{}, pgx.ErrNoRows
		}
	}
	return rec, nil
}

func (t *memTx) ListAttachments(_ context.Context, threadID string) ([]AttachmentRecord, error) {
	var out []AttachmentRecord
	for _, rec := range t.m.attachments {
		if rec.ThreadID != threadID {
			continue
		}
		if rec.ReplyID != nil {
			if _, err := t.GetReply(context.Background(), *rec.ReplyID); err != nil {
				continue
			}
		}
		out = append(out, rec)
	}
	return out, nil
}

func newTestServer(t *testing.T) (http.Handler, *memStore, *stubCore, *stubAttachments) {
	t.Helper()
	store := newMemStore()
	runScope := RunScope{}
	runScope.Run.ID, runScope.Course.ID, runScope.Org.ID = testRunID, testCrsID, testOrgID
	runID := testRunID
	core := &stubCore{
		scopes: map[string]RunScope{testRunID: runScope, "cs101": runScope},
		names:  map[string]string{testUserA: "Asha", testUserB: "Ravi"},
		callers: map[string]struct {
			caller Caller
			grants []Grant
			err    error
		}{
			"dev:asha": {
				caller: Caller{ID: testUserA, DisplayName: "Asha"},
				grants: []Grant{
					{Permission: "post.read", ScopeType: "run", ScopeID: &runID},
					{Permission: "post.create", ScopeType: "run", ScopeID: &runID},
					{Permission: "content.read", ScopeType: "run", ScopeID: &runID},
				},
			},
			"dev:ravi": {
				caller: Caller{ID: testUserB, DisplayName: "Ravi"},
				grants: []Grant{
					{Permission: "post.read", ScopeType: "run", ScopeID: &runID},
					{Permission: "post.moderate", ScopeType: "run", ScopeID: &runID},
					{Permission: "report.handle", ScopeType: "run", ScopeID: &runID},
					{Permission: "grievance.handle", ScopeType: "platform"},
					{Permission: "note.read", ScopeType: "platform"},
					{Permission: "note.create", ScopeType: "platform"},
					{Permission: "infraction.record", ScopeType: "platform"},
				},
			},
			"dev:suspended": {
				caller: Caller{ID: "77777777-7777-4777-8777-777777777777", DisplayName: "Sam", Suspended: true},
				grants: []Grant{},
			},
			"dev:erased": {err: ErrCoreUserErased},
			"dev:outage": {err: ErrCoreUnavailable},
		},
	}
	attach := &stubAttachments{}
	srv := &Server{
		Store:         store,
		Verifier:      auth.Multi{Dev: true},
		Core:          core,
		Pager:         web.NewPager([]byte("01234567890123456789012345678901")),
		Idempotency:   NewMemoryIdempotencyStore(),
		Attachments:   attach,
		CallbackToken: "cb-secret",
	}
	return srv.Handler([]string{"https://app.example"}), store, core, attach
}

func doReq(h http.Handler, method, path, token, body string, headers map[string]string) *httptest.ResponseRecorder {
	var buf *bytes.Reader
	if body != "" {
		buf = bytes.NewReader([]byte(body))
	} else {
		buf = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func TestHealthAndThreadTypes(t *testing.T) {
	h, store, _, _ := newTestServer(t)
	if r := doReq(h, "GET", "/healthz", "", "", nil); r.Code != 200 {
		t.Fatalf("healthz: %d", r.Code)
	}
	if r := doReq(h, "GET", "/readyz", "", "", nil); r.Code != 200 {
		t.Fatalf("readyz: %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/thread-types", "", "", nil); r.Code != 200 {
		t.Fatalf("thread-types: %d", r.Code)
	}
	store.pingErr = errors.New("db down")
	if r := doReq(h, "GET", "/healthz", "", "", nil); r.Code != 503 {
		t.Fatalf("expected 503 when db down, got %d", r.Code)
	}
}

func TestAuthBoundaryAndOutageFailClosed(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	if r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "", "", nil); r.Code != 401 {
		t.Fatalf("missing token: %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "bad-token", "", nil); r.Code != 401 {
		t.Fatalf("invalid token: %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "dev:erased", "", nil); r.Code != 410 {
		t.Fatalf("erased user: %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "dev:outage", "", nil); r.Code != 503 {
		t.Fatalf("core outage should be 503, got %d", r.Code)
	}
	// Suspended user can see grievance capability only.
	r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "dev:suspended", "", nil)
	if r.Code != 200 {
		t.Fatalf("suspended capabilities: %d %s", r.Code, r.Body.String())
	}
	body := decodeMap(t, r)
	if body["suspended"] != true {
		t.Fatalf("expected suspended=true, got %v", body)
	}
	// Suspended user: general list/search refused (403); own grievances list allowed (200).
	if r := doReq(h, "GET", "/forum/api/v1/threads", "dev:suspended", "", nil); r.Code != 403 {
		t.Fatalf("suspended general list expected 403, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads/search", "dev:suspended", `{"type":"discussion"}`, nil); r.Code != 403 {
		t.Fatalf("suspended discussion search expected 403, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "GET", "/forum/api/v1/threads?type=grievance&mine=true", "dev:suspended", "", nil); r.Code != 200 {
		t.Fatalf("suspended own grievance list expected 200, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "GET", "/forum/api/v1/infractions", "dev:suspended", "", nil); r.Code != 403 {
		t.Fatalf("suspended unfiltered infractions list expected 403, got %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/infractions?user=77777777-7777-4777-8777-777777777777", "dev:suspended", "", nil); r.Code != 200 {
		t.Fatalf("suspended own infractions list expected 200, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:suspended", `{"type":"discussion","run":"cs101","title":"Hi","body":"Body"}`, nil); r.Code != 403 {
		t.Fatalf("suspended creating discussion: %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:suspended", `{"type":"grievance","title":"Help","body":"Appeal"}`, nil); r.Code != 201 {
		t.Fatalf("suspended creating grievance: %d %s", r.Code, r.Body.String())
	}
}

func TestThreadLifecycleETagIdempotencyAndPagination(t *testing.T) {
	h, _, _, _ := newTestServer(t)

	// Invalid Idempotency-Key -> 400.
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Q1","body":"Hello"}`, map[string]string{"Idempotency-Key": "nope"}); r.Code != 400 {
		t.Fatalf("invalid idem key: %d", r.Code)
	}

	// Create discussion with Idempotency-Key.
	r1 := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Q1","body":"Hello"}`, map[string]string{"Idempotency-Key": testKey})
	if r1.Code != 201 {
		t.Fatalf("create thread: %d %s", r1.Code, r1.Body.String())
	}
	if r1.Header().Get("ETag") == "" || r1.Header().Get("Location") == "" {
		t.Fatalf("missing ETag or Location headers")
	}
	th := decodeMap(t, r1)
	id := th["id"].(string)
	ref := th["ref"].(string)
	etag := r1.Header().Get("ETag")

	// Replay with same key & body returns exact same id.
	rReplay := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Q1","body":"Hello"}`, map[string]string{"Idempotency-Key": testKey})
	if rReplay.Code != 201 || decodeMap(t, rReplay)["id"] != id {
		t.Fatalf("idempotency replay failed: %d %s", rReplay.Code, rReplay.Body.String())
	}
	// Reuse key with different body -> 422.
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Q2","body":"Diff"}`, map[string]string{"Idempotency-Key": testKey}); r.Code != 422 {
		t.Fatalf("expected 422 idempotency reuse, got %d", r.Code)
	}

	// Lookup by ref works.
	if r := doReq(h, "GET", "/forum/api/v1/threads/"+ref, "dev:asha", "", nil); r.Code != 200 {
		t.Fatalf("get by ref failed: %d", r.Code)
	}

	// PATCH enforces If-Match: 428 missing, 412 stale, 200 matching.
	if r := doReq(h, "PATCH", "/forum/api/v1/threads/"+id, "dev:asha", `{"title":"Updated"}`, nil); r.Code != 428 {
		t.Fatalf("expected 428, got %d", r.Code)
	}
	if r := doReq(h, "PATCH", "/forum/api/v1/threads/"+id, "dev:asha", `{"title":"Updated"}`, map[string]string{"If-Match": `"stale"`}); r.Code != 412 {
		t.Fatalf("expected 412, got %d", r.Code)
	}
	rPatch := doReq(h, "PATCH", "/forum/api/v1/threads/"+id, "dev:asha", `{"title":"Updated"}`, map[string]string{"If-Match": etag, "Content-Type": "application/merge-patch+json"})
	if rPatch.Code != 200 {
		t.Fatalf("patch failed: %d %s", rPatch.Code, rPatch.Body.String())
	}
	etag = rPatch.Header().Get("ETag")

	// Events: author refused (403), handler allowed (200) by ref.
	if r := doReq(h, "GET", "/forum/api/v1/threads/"+ref+"/events", "dev:asha", "", nil); r.Code != 403 {
		t.Fatalf("author reading events should be 403, got %d", r.Code)
	}
	if r := doReq(h, "GET", "/forum/api/v1/threads/"+ref+"/events", "dev:ravi", "", nil); r.Code != 200 {
		t.Fatalf("handler reading events failed: %d", r.Code)
	}

	// Assign & participants (discussions cannot be assigned; grievances can).
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+id+"/assign", "dev:asha", `{"assignee":"`+testUserB+`"}`, map[string]string{"If-Match": etag}); r.Code != 422 {
		t.Fatalf("assign on discussion should be 422, got %d", r.Code)
	}
	rGrv := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"grievance","title":"Grade","body":"Review"}`, nil)
	if rGrv.Code != 201 {
		t.Fatalf("create grievance: %d %s", rGrv.Code, rGrv.Body.String())
	}
	grvID := decodeMap(t, rGrv)["id"].(string)
	grvETag := rGrv.Header().Get("ETag")
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+grvID+"/assign", "dev:asha", `{"assignee":"`+testUserB+`"}`, map[string]string{"If-Match": grvETag}); r.Code != 403 {
		t.Fatalf("non-handler assign should be 403, got %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+grvID+"/assign", "dev:ravi", `{"assignee":"`+testUserA+`"}`, map[string]string{"If-Match": grvETag}); r.Code != 422 {
		t.Fatalf("assigning grievance author should be 422, got %d", r.Code)
	}
	rAssign := doReq(h, "POST", "/forum/api/v1/threads/"+grvID+"/assign", "dev:ravi", `{"assignee":"`+testUserB+`"}`, map[string]string{"If-Match": grvETag})
	if rAssign.Code != 200 {
		t.Fatalf("handler assign failed: %d %s", rAssign.Code, rAssign.Body.String())
	}

	// Second thread + pagination + cursor binding.
	doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Q2","body":"Second"}`, nil)
	rPage1 := doReq(h, "GET", "/forum/api/v1/threads?limit=1", "dev:asha", "", nil)
	p1 := decodeMap(t, rPage1)
	cursor, _ := p1["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("expected next_cursor on page 1: %s", rPage1.Body.String())
	}
	// Cursor bound to Asha must fail for Ravi.
	if r := doReq(h, "GET", "/forum/api/v1/threads?limit=1&cursor="+cursor, "dev:ravi", "", nil); r.Code != 422 {
		t.Fatalf("cross-caller cursor should be 422, got %d", r.Code)
	}
	rPage2 := doReq(h, "GET", "/forum/api/v1/threads?limit=1&cursor="+cursor, "dev:asha", "", nil)
	if rPage2.Code != 200 || len(decodeMap(t, rPage2)["items"].([]any)) != 1 {
		t.Fatalf("page 2 failed: %d %s", rPage2.Code, rPage2.Body.String())
	}

	// Status change: removed stays removed.
	rRem := doReq(h, "POST", "/forum/api/v1/threads/"+id+"/status", "dev:ravi", `{"status":"removed"}`, map[string]string{"If-Match": etag})
	if rRem.Code != 200 {
		t.Fatalf("remove failed: %d %s", rRem.Code, rRem.Body.String())
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+id+"/status", "dev:ravi", `{"status":"open"}`, map[string]string{"If-Match": rRem.Header().Get("ETag")}); r.Code != 409 {
		t.Fatalf("reopening removed thread should be 409, got %d", r.Code)
	}
}

func TestStaffNoteAndRepliesAndAttachmentsAndErasure(t *testing.T) {
	h, store, _, _ := newTestServer(t)

	// Staff note: Asha forbidden, Ravi allowed with picked UUID audience.
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"staff_note","audience":["`+testUserB+`"],"title":"Note","body":"Text"}`, nil); r.Code != 403 {
		t.Fatalf("asha staff_note: %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:ravi", `{"type":"staff_note","audience":["`+testUserA+`"],"subject":{"type":"user","ref":"`+testUserA+`"},"title":"Note","body":"Text"}`, nil); r.Code != 422 {
		t.Fatalf("subject in staff_note audience should be 422, got %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:ravi", `{"type":"staff_note","audience":["`+testUserB+`"],"title":"Note","body":"Text"}`, nil); r.Code != 201 {
		t.Fatalf("ravi staff_note: %d %s", r.Code, r.Body.String())
	}

	// Discussion for replies & attachments.
	rTh := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Attach","body":"Files"}`, nil)
	tid := decodeMap(t, rTh)["id"].(string)

	// Internal reply refused for non-handler, allowed for handler.
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+tid+"/replies", "dev:asha", `{"body":"secret","internal":true}`, nil); r.Code != 403 {
		t.Fatalf("asha internal reply: %d", r.Code)
	}
	rInt := doReq(h, "POST", "/forum/api/v1/threads/"+tid+"/replies", "dev:ravi", `{"body":"mod note","internal":true}`, nil)
	if rInt.Code != 201 {
		t.Fatalf("ravi internal reply: %d %s", rInt.Code, rInt.Body.String())
	}
	// Asha must not see internal reply.
	rListA := decodeMap(t, doReq(h, "GET", "/forum/api/v1/threads/"+tid+"/replies", "dev:asha", "", nil))
	if len(rListA["items"].([]any)) != 0 {
		t.Fatalf("internal reply leaked to learner")
	}

	// Attachment validation + scan enforcement.
	sha := strings.Repeat("a", 64)
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+tid+"/attachments", "dev:asha", `{"name":"../evil.exe","content_type":"application/octet-stream","size_bytes":10,"sha256":"bad"}`, nil); r.Code != 422 {
		t.Fatalf("invalid attachment should be 422, got %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/threads/"+tid+"/attachments", "dev:ravi", `{"name":"ok.png","content_type":"image/png","size_bytes":10,"sha256":"`+sha+`"}`, nil); r.Code != 403 {
		t.Fatalf("non-author thread attachment should be 403, got %d", r.Code)
	}
	rAtt := doReq(h, "POST", "/forum/api/v1/threads/"+tid+"/attachments", "dev:asha", `{"name":"ok.png","content_type":"image/png","size_bytes":10,"sha256":"`+sha+`"}`, nil)
	if rAtt.Code != 201 {
		t.Fatalf("create attachment failed: %d %s", rAtt.Code, rAtt.Body.String())
	}
	attID := decodeMap(t, rAtt)["attachment"].(map[string]any)["id"].(string)

	// Pending attachment cannot be downloaded (409).
	if r := doReq(h, "GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 409 {
		t.Fatalf("pending attachment download should be 409, got %d", r.Code)
	}
	// Blocked attachment returns 403.
	rec := store.attachments[attID]
	rec.ScanStatus = "blocked"
	store.attachments[attID] = rec
	if r := doReq(h, "GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil); r.Code != 403 {
		t.Fatalf("blocked attachment download should be 403, got %d", r.Code)
	}
	// Clean attachment returns signed download URL.
	rec.ScanStatus = "clean"
	store.attachments[attID] = rec
	rDL := doReq(h, "GET", "/forum/api/v1/attachments/"+attID+"/download", "dev:asha", "", nil)
	if rDL.Code != 200 || decodeMap(t, rDL)["url"] == "" {
		t.Fatalf("clean attachment download failed: %d %s", rDL.Code, rDL.Body.String())
	}

	// Internal erasure callback auth + execution.
	if r := doReq(h, "POST", "/forum/api/v1/internal/erasures", "wrong-secret", `{"user":"`+testUserA+`"}`, nil); r.Code != 401 {
		t.Fatalf("wrong callback token should be 401, got %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/internal/erasures", "cb-secret", `{"user":"`+testUserA+`"}`, nil); r.Code != 202 {
		t.Fatalf("erasure failed: %d %s", r.Code, r.Body.String())
	}
	if len(store.erased) != 1 || store.erased[0] != testUserA {
		t.Fatalf("expected user erased, got %v", store.erased)
	}

	// Internal notes callback: auth, required Idempotency-Key, create, idempotent replay.
	noteBody := `{"run":"cs101","author":"` + testUserB + `","audience":["` + testUserA + `"],"title":"Run rejected","body":"Missing captions"}`
	if r := doReq(h, "POST", "/forum/api/v1/internal/notes", "wrong-secret", noteBody, map[string]string{"Idempotency-Key": testKey}); r.Code != 401 {
		t.Fatalf("wrong callback token on internal note expected 401, got %d", r.Code)
	}
	if r := doReq(h, "POST", "/forum/api/v1/internal/notes", "cb-secret", noteBody, nil); r.Code != 400 {
		t.Fatalf("missing Idempotency-Key on internal note expected 400, got %d", r.Code)
	}
	rIN1 := doReq(h, "POST", "/forum/api/v1/internal/notes", "cb-secret", noteBody, map[string]string{"Idempotency-Key": testKey})
	if rIN1.Code != 201 {
		t.Fatalf("internal note create expected 201, got %d %s", rIN1.Code, rIN1.Body.String())
	}
	rIN2 := doReq(h, "POST", "/forum/api/v1/internal/notes", "cb-secret", noteBody, map[string]string{"Idempotency-Key": testKey})
	if rIN2.Code != 201 || decodeMap(t, rIN2)["id"] != decodeMap(t, rIN1)["id"] {
		t.Fatalf("internal note replay failed: %d %s", rIN2.Code, rIN2.Body.String())
	}
}

// A commit that fails must not leave the caller with an answer of success.
func TestNoSuccessBeforeCommit(t *testing.T) {
	h, store, _, _ := newTestServer(t)
	const create = `{"type":"discussion","run":"cs101","title":"Hello","body":"World"}`
	made := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", create, nil)
	if made.Code != 201 || made.Header().Get("ETag") == "" || made.Header().Get("Location") == "" {
		t.Fatalf("create: %d %v %s", made.Code, made.Header(), made.Body.String())
	}
	id := decodeMap(t, made)["id"].(string)

	store.commitErr = errors.New("connection lost")
	for name, r := range map[string]*httptest.ResponseRecorder{
		"create": doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", create, nil),
		"edit": doReq(h, "PATCH", "/forum/api/v1/threads/"+id, "dev:asha", `{"title":"New"}`,
			map[string]string{"If-Match": made.Header().Get("ETag")}),
		"reply": doReq(h, "POST", "/forum/api/v1/threads/"+id+"/replies", "dev:asha", `{"body":"b"}`, nil),
	} {
		if r.Code != 500 || r.Header().Get("ETag") != "" || r.Header().Get("Location") != "" {
			t.Errorf("%s with a failed commit: %d %v %s", name, r.Code, r.Header(), r.Body.String())
		}
	}
}

func TestMapDBError(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{pgx.ErrNoRows, 404},
		{&pgconn.PgError{Code: "22P02"}, 422},
		{&pgconn.PgError{Code: "23505"}, 409},
		{&pgconn.PgError{Code: "42501"}, 403},
		{&pgconn.PgError{Code: "23514", Message: "forbidden"}, 422},
		{&pgconn.PgError{Code: "23514", Message: "invalid-transition"}, 409},
		{&pgconn.PgError{Code: "23514", Message: "not-editable"}, 403},
		{&pgconn.PgError{Code: "23514", Message: "thread-closed"}, 409},
		{&pgconn.PgError{Code: "23514", Message: "target-not-found"}, 422},
		{&pgconn.PgError{Code: "23514", Message: "run-required"}, 422},
		{&pgconn.PgError{Code: "23514", Message: "user-erased"}, 410},
		{&pgconn.PgError{Code: "23514", ConstraintName: "thread_assignee_not_author"}, 422},
		{&pgconn.PgError{Code: "23514", ConstraintName: "thread_audience_subject"}, 422},
		{&pgconn.PgError{Code: "23514", ConstraintName: "thread_excluded"}, 422},
		{&pgconn.PgError{Code: "23514", ConstraintName: "thread_resolution"}, 422},
		{&pgconn.PgError{Code: "23505", ConstraintName: "thread_one_appeal_idx"}, 409},
	}
	for _, tc := range cases {
		var we *web.Error
		if err := mapDBError(tc.err); !errors.As(err, &we) || we.Kind.Status != tc.want {
			t.Fatalf("err=%v got=%v want status %d", tc.err, err, tc.want)
		}
	}
}

// problemType is the last part of the type of a problem.
func problemType(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	typ, _ := decodeMap(t, rec)["type"].(string)
	return typ[strings.LastIndex(typ, "/")+1:]
}

func TestTextThatPostgreSQLRefuses(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	for path, want := range map[string]int{
		"/threads?q=%00": 422, "/threads?q=%ff": 422, "/threads?status=%00": 422, "/threads?a%00=1": 422,
		"/infractions?run=%00": 422, "/threads/%00": 404, "/threads/%ff/replies": 404, "/threads?q=%E0%A4%85": 200,
	} {
		if r := doReq(h, "GET", "/forum/api/v1"+path, "dev:asha", "", nil); r.Code != want {
			t.Errorf("GET %s: %d, want %d: %s", path, r.Code, want, r.Body.String())
		}
	}
	for _, body := range []string{`{"type":"grievance","title":"a\u0000","body":"b"}`, "{\"type\":\"grievance\",\"title\":\"a\xff\",\"body\":\"b\"}"} {
		if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", body, nil); r.Code != 422 {
			t.Errorf("POST %q: %d %s", body, r.Code, r.Body.String())
		}
	}
}

func TestOnboardingGate(t *testing.T) {
	h, _, core, _ := newTestServer(t)
	setOnboarding := func(token string, v bool) {
		c := core.callers[token]
		c.caller.Onboarding = v
		core.callers[token] = c
	}
	setOnboarding("dev:asha", true)
	setOnboarding("dev:suspended", true)
	const grievance = `{"type":"grievance","title":"Help","body":"Please"}`
	key := map[string]string{IdempotencyHeader: testKey}

	for _, call := range [][3]string{
		{"GET", "/threads", ""}, {"GET", "/threads?type=grievance&mine=true", ""}, {"GET", "/threads/DIS-2026-000001", ""},
		{"GET", "/infractions", ""}, {"POST", "/threads/search", `{}`}, {"POST", "/threads", grievance},
		{"POST", "/threads", `{"type":"discussion","run":"cs101","title":"Hi","body":"Hi"}`},
	} {
		r := doReq(h, call[0], "/forum/api/v1"+call[1], "dev:asha", call[2], key)
		if r.Code != 403 || problemType(t, r) != "onboarding-required" {
			t.Errorf("%s %s before on-boarding: %d %s", call[0], call[1], r.Code, r.Body.String())
		}
	}
	// Public data and what the UI asks at the start still answer.
	if r := doReq(h, "GET", "/forum/api/v1/thread-types", "", "", nil); r.Code != 200 {
		t.Errorf("thread-types: %d", r.Code)
	}
	for _, q := range []string{"", "?run=cs101", "?run=none"} {
		r := doReq(h, "GET", "/forum/api/v1/me/capabilities"+q, "dev:asha", "", nil)
		if got := strings.TrimSpace(r.Body.String()); r.Code != 200 || got != `{"create":[],"handle":[],"infraction_record":false,"onboarding_required":true,"suspended":false}` {
			t.Errorf("capabilities%s before on-boarding: %d %s", q, r.Code, got)
		}
	}
	// A suspended User keeps their grievances, as they keep the privacy calls in Core.
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:suspended", grievance, nil); r.Code != 201 {
		t.Errorf("grievance of a suspended user: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "GET", "/forum/api/v1/me/capabilities", "dev:suspended", "", nil); r.Code != 200 || decodeMap(t, r)["suspended"] != true {
		t.Errorf("capabilities of a suspended user: %d %s", r.Code, r.Body.String())
	}
	// The refusal is not kept for the Idempotency-Key.
	setOnboarding("dev:asha", false)
	if r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", grievance, key); r.Code != 201 {
		t.Errorf("after on-boarding: %d %s", r.Code, r.Body.String())
	}
}

func TestRunThatIsNotPublished(t *testing.T) {
	h, _, core, _ := newTestServer(t)
	draft := RunScope{}
	draft.Run.ID, draft.Course.ID, draft.Org.ID = "0d0d0d0d-0d0d-4d0d-8d0d-0d0d0d0d0d0d", testCrsID, testOrgID
	core.scopes["draft1"] = draft
	core.hidden = map[string]bool{draft.Run.ID: true}
	course := testCrsID
	add := func(token, id string, grants ...Grant) {
		c := core.callers[token]
		c.caller, c.grants = Caller{ID: id, DisplayName: token}, grants
		core.callers[token] = c
	}
	platform := func(p string) Grant { return Grant{Permission: p, ScopeType: "platform"} }
	add("dev:outsider", "88888888-8888-4888-8888-888888888881", platform("content.read"), platform("post.read"), platform("post.create"))
	add("dev:author", "88888888-8888-4888-8888-888888888882", Grant{Permission: "run.write", ScopeType: "course", ScopeID: &course})
	add("dev:learner", "88888888-8888-4888-8888-888888888883", Grant{Permission: "content.read", ScopeType: "run", ScopeID: &draft.Run.ID})
	add("dev:moderator", "88888888-8888-4888-8888-888888888884", platform("post.moderate"))

	post := func(typ, run string) [3]string {
		return [3]string{"POST", "/threads", fmt.Sprintf(`{"type":%q,"run":%q,"title":"Hi","body":"Hi"}`, typ, run)}
	}
	get := func(path string) [3]string { return [3]string{"GET", path, ""} }
	do := func(token string, c [3]string) *httptest.ResponseRecorder {
		return doReq(h, c[0], "/forum/api/v1"+c[1], token, c[2], nil)
	}
	// An outsider cannot tell it from a run that does not exist.
	for _, calls := range [][2][3]string{
		{get("/me/capabilities?run=draft1"), get("/me/capabilities?run=none")},
		{get("/threads?run=draft1"), get("/threads?run=none")},
		{get("/infractions?run=draft1"), get("/infractions?run=none")},
		{post("content_report", "draft1"), post("content_report", "none")},
		{post("discussion", "draft1"), post("discussion", "none")},
		{post("grievance", "draft1"), post("grievance", "none")},
	} {
		r, unknown := do("dev:outsider", calls[0]), do("dev:outsider", calls[1])
		if r.Code != 404 || unknown.Code != 404 || decodeMap(t, r)["detail"] != decodeMap(t, unknown)["detail"] {
			t.Errorf("outsider, %s %s: %d %s, unknown %d %s", calls[0][0], calls[0][1], r.Code, r.Body.String(), unknown.Code, unknown.Body.String())
		}
	}
	for _, c := range []struct {
		token string
		call  [3]string
		want  int
	}{
		{"dev:outsider", get("/me/capabilities?run=cs101"), 200},
		{"dev:outsider", post("content_report", "cs101"), 201},
		{"dev:author", get("/me/capabilities?run=draft1"), 200},
		{"dev:author", get("/threads?run=draft1"), 200},
		{"dev:author", post("grievance", "draft1"), 201},
		{"dev:learner", get("/me/capabilities?run=draft1"), 200},
		{"dev:learner", post("content_report", "draft1"), 201},
		{"dev:moderator", get("/me/capabilities?run=draft1"), 200},
		{"dev:suspended", post("grievance", "draft1"), 201},
	} {
		if r := do(c.token, c.call); r.Code != c.want {
			t.Errorf("%s, %s %s: %d, want %d: %s", c.token, c.call[0], c.call[1], r.Code, c.want, r.Body.String())
		}
	}
}

// The objects of docs/forum/api.md are there beside the flat fields.
func TestObjectsOfTheSpec(t *testing.T) {
	h, store, core, _ := newTestServer(t)
	asJSON := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	r := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"content_report","run":"cs101","title":"Typo","body":"Here","subject":{"type":"item","ref":"a3f-0b2-07"}}`, nil)
	th := decodeMap(t, r)
	for field, want := range map[string]string{
		"run": `{"id":"` + testRunID + `"}`, "run_id": `"` + testRunID + `"`, "target": `null`,
		"subject": `{"ref":"a3f-0b2-07","type":"item"}`, "subject_ref": `"a3f-0b2-07"`,
		"author": `{"display_name":"Asha","id":"` + testUserA + `"}`, "author_id": `"` + testUserA + `"`, "author_name": `"Asha"`, "assignee": `null`,
	} {
		if got := asJSON(th[field]); got != want {
			t.Errorf("thread %s: %s, want %s", field, got, want)
		}
	}
	path := "/forum/api/v1/threads/" + th["id"].(string)
	rep := decodeMap(t, doReq(h, "POST", path+"/replies", "dev:asha", `{"body":"More"}`, nil))
	if rep["thread"] != th["id"] || rep["thread_id"] != th["id"] || asJSON(rep["author"]) != asJSON(th["author"]) {
		t.Errorf("reply: %v", rep)
	}
	att := decodeMap(t, doReq(h, "POST", path+"/attachments", "dev:asha",
		fmt.Sprintf(`{"name":"a.png","content_type":"image/png","size_bytes":1,"sha256":"%s","reply":"%s"}`, strings.Repeat("a", 64), rep["id"]), nil))["attachment"].(map[string]any)
	if att["reply"] != rep["id"] || att["reply_id"] != rep["id"] || att["thread"] != th["id"] {
		t.Errorf("attachment: %v", att)
	}
	// With no name there is no object, so a client never shows an empty name.
	store.users, core.names = map[string]string{}, nil
	if got := decodeMap(t, doReq(h, "GET", path, "dev:asha", "", nil)); got["author"] != nil || got["author_id"] != testUserA {
		t.Errorf("author without a name: %v, %v", got["author"], got["author_id"])
	}

	// A reply to a closed thread has a problem type of its own.
	made := doReq(h, "POST", "/forum/api/v1/threads", "dev:asha", `{"type":"grievance","title":"Help","body":"Please"}`, nil)
	path = "/forum/api/v1/threads/" + decodeMap(t, made)["id"].(string)
	if r := doReq(h, "POST", path+"/status", "dev:asha", `{"status":"withdrawn"}`, map[string]string{"If-Match": made.Header().Get("ETag")}); r.Code != 200 {
		t.Fatalf("withdraw: %d %s", r.Code, r.Body.String())
	}
	if r := doReq(h, "POST", path+"/replies", "dev:asha", `{"body":"Late"}`, nil); r.Code != 409 || problemType(t, r) != "thread-closed" {
		t.Errorf("reply to a closed thread: %d %s", r.Code, r.Body.String())
	}
	var we *web.Error
	if err := mapDBError(&pgconn.PgError{Code: "23514", Message: "thread-closed"}); !errors.As(err, &we) || we.Kind.Suffix != "thread-closed" {
		t.Errorf("thread-closed of the database: %v", err)
	}
}

// No handler may call Core while its transaction holds a database connection.
func TestNoCoreCallInTransaction(t *testing.T) {
	h, store, core, _ := newTestServer(t)
	calls := 0
	core.called = func() {
		calls++
		if !store.mu.TryLock() {
			t.Error("a call to Core inside a transaction")
			return
		}
		store.mu.Unlock()
	}
	// The stored names are taken away each time, so that a handler has to ask Core.
	do := func(method, path, token, body, etag string, want int) map[string]any {
		t.Helper()
		store.users = map[string]string{}
		r := doReq(h, method, "/forum/api/v1"+path, token, body, map[string]string{"If-Match": etag})
		if r.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.Code, want, r.Body.String())
		}
		out := decodeMap(t, r)
		out["etag"] = r.Header().Get("ETag")
		return out
	}
	tag := func(v map[string]any) string { return v["etag"].(string) }

	th := do("POST", "/threads", "dev:asha", `{"type":"discussion","run":"cs101","title":"Hi","body":"Hi"}`, "", 201)
	path := "/threads/" + th["id"].(string)
	th = do("PATCH", path, "dev:asha", `{"title":"Hello"}`, tag(th), 200)
	if th["author_name"] != "Asha" {
		t.Errorf("a name that only Core has: %v", th["author_name"])
	}
	rep := do("POST", path+"/replies", "dev:ravi", `{"body":"Yes"}`, "", 201)
	rep = do("PATCH", "/replies/"+rep["id"].(string), "dev:ravi", `{"body":"Yes!"}`, tag(rep), 200)
	if rep["author_name"] != "Ravi" {
		t.Errorf("a name that only Core has: %v", rep["author_name"])
	}
	do("POST", "/replies/"+rep["id"].(string)+"/status", "dev:ravi", `{"status":"hidden"}`, tag(rep), 200)
	do("GET", path+"/replies", "dev:ravi", "", "", 200)
	th = do("GET", path, "dev:ravi", "", "", 200)
	do("POST", path+"/status", "dev:ravi", `{"status":"locked"}`, tag(th), 200)
	do("GET", path+"/events", "dev:ravi", "", "", 200)
	do("GET", "/threads?run=cs101", "dev:asha", "", "", 200)
	do("POST", "/threads/search", "dev:asha", `{"run":"cs101"}`, "", 200)
	do("GET", "/me/capabilities?run=cs101", "dev:asha", "", "", 200)

	gr := do("POST", "/threads", "dev:asha", `{"type":"grievance","run":"cs101","title":"Help","body":"Please"}`, "", 201)
	gr = do("POST", "/threads/"+gr["id"].(string)+"/assign", "dev:ravi", `{"assignee":"`+testUserB+`"}`, tag(gr), 200)
	do("PUT", "/threads/"+gr["id"].(string)+"/participants", "dev:ravi", `{"users":["`+testUserA+`"]}`, tag(gr), 200)
	do("POST", "/threads", "dev:ravi", `{"type":"staff_note","run":"cs101","title":"Note","body":"Note","audience":["`+testUserA+`"]}`, "", 201)

	inf := do("POST", "/infractions", "dev:ravi", `{"user_id":"`+testUserA+`","run":"cs101","reason":"abuse","body":"Spam"}`, "", 201)
	do("GET", "/infractions?run=cs101", "dev:ravi", "", "", 200)
	inf = do("GET", "/infractions/"+inf["id"].(string), "dev:ravi", "", "", 200)
	other := core.callers["dev:ravi"] // Who recorded it may not overturn it.
	other.caller.ID = testOrgID
	core.callers["dev:other"] = other
	do("POST", "/infractions/"+inf["id"].(string)+"/overturn", "dev:other", "", tag(inf), 200)
	if calls < 20 {
		t.Errorf("only %d calls to Core, the test does not reach them", calls)
	}
}
