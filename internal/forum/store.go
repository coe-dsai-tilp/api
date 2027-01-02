package forum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
)

// ThreadType is one row of thread_type in pgdb/src/forum.
type ThreadType struct {
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	RefPrefix   string   `json:"ref_prefix"`
	RunRequired bool     `json:"run_required"`
	Visibility  string   `json:"visibility"`
	Statuses    []string `json:"statuses"`
	EditMinutes *int     `json:"edit_minutes"`
	AckHours    *int     `json:"ack_hours"`
	DueDays     *int     `json:"due_days"`
}

// ReportedPostRecord is a snapshot of a reported discussion post or reply.
// RLS restricts SELECT to post_report handlers only.
type ReportedPostRecord struct {
	ReportID   string     `json:"report_id"`
	AuthorID   string     `json:"author_id"`
	AuthorName string     `json:"author_name,omitempty"`
	Title      *string    `json:"title,omitempty"`
	Body       string     `json:"body"`
	PostedAt   time.Time  `json:"-"`
	EditedAt   *time.Time `json:"-"`
	CreatedAt  time.Time  `json:"-"`
}

type ReportedPostView struct {
	AuthorID   string   `json:"author_id"`
	AuthorName string   `json:"author_name,omitempty"`
	Title      *string  `json:"title,omitempty"`
	Body       string   `json:"body"`
	PostedAt   ist.Time `json:"posted_at"`
	EditedAt   ist.Time `json:"edited_at"`
	CreatedAt  ist.Time `json:"created_at"`
}

func (r ReportedPostRecord) view() *ReportedPostView {
	return &ReportedPostView{
		AuthorID:   r.AuthorID,
		AuthorName: r.AuthorName,
		Title:      r.Title,
		Body:       r.Body,
		PostedAt:   ist.Of(r.PostedAt),
		EditedAt:   ist.OfPtr(r.EditedAt),
		CreatedAt:  ist.Of(r.CreatedAt),
	}
}

// InfractionRecord is one row of infraction in pgdb/src/forum.
type InfractionRecord struct {
	ID           string     `json:"id"`
	Ref          string     `json:"ref"`
	UserID       string     `json:"user_id"`
	UserName     string     `json:"user_name,omitempty"`
	RunID        *string    `json:"run_id"`
	CourseID     *string    `json:"course_id"`
	OrgID        *string    `json:"org_id"`
	ReportID     *string    `json:"report_id"`
	Reason       string     `json:"reason"`
	Body         string     `json:"body"`
	RecordedBy   string     `json:"recorded_by"`
	RecordedName string     `json:"recorded_by_name,omitempty"`
	Status       string     `json:"status"`
	OverturnedBy *string    `json:"overturned_by"`
	OverturnedAt *time.Time `json:"-"`
	CreatedAt    time.Time  `json:"-"`
	UpdatedAt    time.Time  `json:"-"`
}

type InfractionView struct {
	ID           string   `json:"id"`
	Ref          string   `json:"ref"`
	UserID       string   `json:"user_id"`
	UserName     string   `json:"user_name,omitempty"`
	RunID        *string  `json:"run_id"`
	CourseID     *string  `json:"course_id"`
	OrgID        *string  `json:"org_id"`
	ReportID     *string  `json:"report_id"`
	Reason       string   `json:"reason"`
	Body         string   `json:"body"`
	RecordedBy   string   `json:"recorded_by"`
	RecordedName string   `json:"recorded_by_name,omitempty"`
	Status       string   `json:"status"`
	OverturnedBy *string  `json:"overturned_by"`
	OverturnedAt ist.Time `json:"overturned_at"`
	CreatedAt    ist.Time `json:"created_at"`
	UpdatedAt    ist.Time `json:"updated_at"`
}

func (r InfractionRecord) view() InfractionView {
	return InfractionView{
		ID:           r.ID,
		Ref:          r.Ref,
		UserID:       r.UserID,
		UserName:     r.UserName,
		RunID:        r.RunID,
		CourseID:     r.CourseID,
		OrgID:        r.OrgID,
		ReportID:     r.ReportID,
		Reason:       r.Reason,
		Body:         r.Body,
		RecordedBy:   r.RecordedBy,
		RecordedName: r.RecordedName,
		Status:       r.Status,
		OverturnedBy: r.OverturnedBy,
		OverturnedAt: ist.OfPtr(r.OverturnedAt),
		CreatedAt:    ist.Of(r.CreatedAt),
		UpdatedAt:    ist.Of(r.UpdatedAt),
	}
}

// ThreadRecord is the internal representation of a row in thread.
type ThreadRecord struct {
	ID             string              `json:"id"`
	Ref            string              `json:"ref"`
	Type           string              `json:"type"`
	RunID          *string             `json:"run_id"`
	CourseID       *string             `json:"course_id"`
	OrgID          *string             `json:"org_id"`
	SubjectType    *string             `json:"subject_type"`
	SubjectRef     *string             `json:"subject_ref"`
	Reason         *string             `json:"reason"`
	TargetThreadID *string             `json:"target_thread_id"`
	TargetReplyID  *string             `json:"target_reply_id"`
	InfractionID   *string             `json:"infraction_id"`
	Audience       []string            `json:"audience"`
	ExcludedID     *string             `json:"-"`
	AuthorID       string              `json:"author_id"`
	AuthorName     string              `json:"author_name,omitempty"`
	Participants   []string            `json:"participants"`
	Title          string              `json:"title"`
	Body           string              `json:"body"`
	Status         string              `json:"status"`
	AssigneeID     *string             `json:"assignee_id"`
	AssigneeName   *string             `json:"assignee_name,omitempty"`
	AckDueAt       *time.Time          `json:"-"`
	DueAt          *time.Time          `json:"-"`
	AcknowledgedAt *time.Time          `json:"-"`
	Resolution     *string             `json:"resolution"`
	ResolvedBy     *string             `json:"resolved_by"`
	ResolvedAt     *time.Time          `json:"-"`
	ClosedAt       *time.Time          `json:"-"`
	EditedAt       *time.Time          `json:"-"`
	LastActivityAt time.Time           `json:"-"`
	CreatedAt      time.Time           `json:"-"`
	UpdatedAt      time.Time           `json:"-"`
	ReplyCount     int                 `json:"reply_count"`
	ReportedPost   *ReportedPostRecord `json:"-"`
	Names          map[string]string   `json:"-"`
}

// ThreadCan reports what the caller may do on a thread right now.
// Server handlers still enforce every rule in code and PostgreSQL RLS.
type ThreadCan struct {
	Reply    bool `json:"reply"`
	Edit     bool `json:"edit"`
	Withdraw bool `json:"withdraw"`
	Handle   bool `json:"handle"`
}

// ReplyCan reports what the caller may do on a reply right now.
type ReplyCan struct {
	Edit     bool `json:"edit"`
	Moderate bool `json:"moderate"`
}

// RunRef, Subject and Target are objects of docs/forum/api.md. The flat fields
// beside them in a ThreadView stay for clients that read those.
type RunRef struct {
	ID string `json:"id"`
}

type Subject struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type Target struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// userRef is nil when the name is not known. The id is then still in the flat field.
func userRef(id, name string) *UserName {
	if name == "" {
		return nil
	}
	return &UserName{ID: id, DisplayName: name}
}

type ThreadView struct {
	ID             string            `json:"id"`
	Ref            string            `json:"ref"`
	Type           string            `json:"type"`
	Run            *RunRef           `json:"run"`
	Subject        *Subject          `json:"subject"`
	Target         *Target           `json:"target"`
	Author         *UserName         `json:"author,omitempty"`
	Assignee       *UserName         `json:"assignee,omitempty"`
	RunID          *string           `json:"run_id"`
	CourseID       *string           `json:"course_id"`
	OrgID          *string           `json:"org_id"`
	SubjectType    *string           `json:"subject_type"`
	SubjectRef     *string           `json:"subject_ref"`
	Reason         *string           `json:"reason,omitempty"`
	TargetThreadID *string           `json:"target_thread_id"`
	TargetReplyID  *string           `json:"target_reply_id"`
	InfractionID   *string           `json:"infraction_id,omitempty"`
	Audience       []string          `json:"audience"`
	AuthorID       string            `json:"author_id"`
	AuthorName     string            `json:"author_name,omitempty"`
	Participants   []string          `json:"participants"`
	Title          string            `json:"title"`
	Body           string            `json:"body"`
	Status         string            `json:"status"`
	AssigneeID     *string           `json:"assignee_id"`
	AssigneeName   *string           `json:"assignee_name,omitempty"`
	AckDueAt       ist.Time          `json:"ack_due_at"`
	DueAt          ist.Time          `json:"due_at"`
	AcknowledgedAt ist.Time          `json:"acknowledged_at"`
	Resolution     *string           `json:"resolution"`
	ResolvedBy     *string           `json:"resolved_by"`
	ResolvedAt     ist.Time          `json:"resolved_at"`
	ClosedAt       ist.Time          `json:"closed_at"`
	EditedAt       ist.Time          `json:"edited_at"`
	LastActivityAt ist.Time          `json:"last_activity_at"`
	CreatedAt      ist.Time          `json:"created_at"`
	UpdatedAt      ist.Time          `json:"updated_at"`
	ReplyCount     int               `json:"reply_count"`
	ReportedPost   *ReportedPostView `json:"reported_post,omitempty"`
	Names          map[string]string `json:"names,omitempty"`
	Can            *ThreadCan        `json:"can,omitempty"`
	Warnings       []string          `json:"warnings,omitempty"`
}

func (r ThreadRecord) view() ThreadView {
	parts := r.Participants
	if parts == nil {
		parts = []string{}
	}
	aud := r.Audience
	if aud == nil {
		aud = []string{}
	}
	var rp *ReportedPostView
	if r.ReportedPost != nil {
		rp = r.ReportedPost.view()
	}
	var run *RunRef
	if r.RunID != nil {
		run = &RunRef{ID: *r.RunID}
	}
	var subject *Subject
	if r.SubjectType != nil && r.SubjectRef != nil {
		subject = &Subject{Type: *r.SubjectType, Ref: *r.SubjectRef}
	}
	var target *Target
	if r.TargetReplyID != nil {
		target = &Target{Kind: "reply", ID: *r.TargetReplyID}
	} else if r.TargetThreadID != nil {
		target = &Target{Kind: "thread", ID: *r.TargetThreadID}
	}
	var assignee *UserName
	if r.AssigneeID != nil && r.AssigneeName != nil {
		assignee = userRef(*r.AssigneeID, *r.AssigneeName)
	}
	return ThreadView{
		Run:            run,
		Subject:        subject,
		Target:         target,
		Author:         userRef(r.AuthorID, r.AuthorName),
		Assignee:       assignee,
		ID:             r.ID,
		Ref:            r.Ref,
		Type:           r.Type,
		RunID:          r.RunID,
		CourseID:       r.CourseID,
		OrgID:          r.OrgID,
		SubjectType:    r.SubjectType,
		SubjectRef:     r.SubjectRef,
		Reason:         r.Reason,
		TargetThreadID: r.TargetThreadID,
		TargetReplyID:  r.TargetReplyID,
		InfractionID:   r.InfractionID,
		Audience:       aud,
		AuthorID:       r.AuthorID,
		AuthorName:     r.AuthorName,
		Participants:   parts,
		Title:          r.Title,
		Body:           r.Body,
		Status:         r.Status,
		AssigneeID:     r.AssigneeID,
		AssigneeName:   r.AssigneeName,
		AckDueAt:       ist.OfPtr(r.AckDueAt),
		DueAt:          ist.OfPtr(r.DueAt),
		AcknowledgedAt: ist.OfPtr(r.AcknowledgedAt),
		Resolution:     r.Resolution,
		ResolvedBy:     r.ResolvedBy,
		ResolvedAt:     ist.OfPtr(r.ResolvedAt),
		ClosedAt:       ist.OfPtr(r.ClosedAt),
		EditedAt:       ist.OfPtr(r.EditedAt),
		LastActivityAt: ist.Of(r.LastActivityAt),
		CreatedAt:      ist.Of(r.CreatedAt),
		UpdatedAt:      ist.Of(r.UpdatedAt),
		ReplyCount:     r.ReplyCount,
		ReportedPost:   rp,
		Names:          r.Names,
	}
}

type ReplyRecord struct {
	ID         string     `json:"id"`
	ThreadID   string     `json:"thread_id"`
	AuthorID   string     `json:"author_id"`
	AuthorName string     `json:"author_name,omitempty"`
	Internal   bool       `json:"internal"`
	Status     string     `json:"status"`
	Body       string     `json:"body"`
	EditedAt   *time.Time `json:"-"`
	CreatedAt  time.Time  `json:"-"`
	UpdatedAt  time.Time  `json:"-"`
}

type ReplyView struct {
	ID         string    `json:"id"`
	Thread     string    `json:"thread"`
	Author     *UserName `json:"author,omitempty"`
	ThreadID   string    `json:"thread_id"`
	AuthorID   string    `json:"author_id"`
	AuthorName string    `json:"author_name,omitempty"`
	Internal   bool      `json:"internal"`
	Status     string    `json:"status"`
	Body       string    `json:"body"`
	EditedAt   ist.Time  `json:"edited_at"`
	CreatedAt  ist.Time  `json:"created_at"`
	UpdatedAt  ist.Time  `json:"updated_at"`
	ETag       string    `json:"etag,omitempty"`
	Can        *ReplyCan `json:"can,omitempty"`
}

func (r ReplyRecord) view() ReplyView {
	return ReplyView{
		ID:         r.ID,
		Thread:     r.ThreadID,
		Author:     userRef(r.AuthorID, r.AuthorName),
		ThreadID:   r.ThreadID,
		AuthorID:   r.AuthorID,
		AuthorName: r.AuthorName,
		Internal:   r.Internal,
		Status:     r.Status,
		Body:       r.Body,
		EditedAt:   ist.OfPtr(r.EditedAt),
		CreatedAt:  ist.Of(r.CreatedAt),
		UpdatedAt:  ist.Of(r.UpdatedAt),
	}
}

type EventRecord struct {
	ID        string          `json:"id"`
	ThreadID  string          `json:"thread_id"`
	ReplyID   *string         `json:"reply_id,omitempty"`
	ActorID   *string         `json:"actor_id"`
	ActorName *string         `json:"actor_name,omitempty"`
	Action    string          `json:"action"`
	Detail    json.RawMessage `json:"detail"`
	At        time.Time       `json:"-"`
}

type EventView struct {
	ID        string            `json:"id"`
	Actor     *UserName         `json:"actor,omitempty"`
	ThreadID  string            `json:"thread_id"`
	ReplyID   *string           `json:"reply_id,omitempty"`
	ActorID   *string           `json:"actor_id"`
	ActorName *string           `json:"actor_name,omitempty"`
	Action    string            `json:"action"`
	Detail    json.RawMessage   `json:"detail"`
	Names     map[string]string `json:"names,omitempty"`
	At        ist.Time          `json:"at"`
}

func (e EventRecord) view() EventView {
	detail := e.Detail
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	var actor *UserName
	if e.ActorID != nil && e.ActorName != nil {
		actor = userRef(*e.ActorID, *e.ActorName)
	}
	return EventView{
		ID:        e.ID,
		Actor:     actor,
		ThreadID:  e.ThreadID,
		ReplyID:   e.ReplyID,
		ActorID:   e.ActorID,
		ActorName: e.ActorName,
		Action:    e.Action,
		Detail:    detail,
		At:        ist.Of(e.At),
	}
}

type AttachmentRecord struct {
	ID          string    `json:"id"`
	ThreadID    string    `json:"thread_id"`
	ReplyID     *string   `json:"reply_id"`
	UploadedBy  string    `json:"uploaded_by"`
	Name        string    `json:"name"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	StorageKey  string    `json:"-"`
	SHA256      string    `json:"sha256"`
	ScanStatus  string    `json:"scan_status"`
	CreatedAt   time.Time `json:"-"`
}

type AttachmentView struct {
	ID          string   `json:"id"`
	Thread      string   `json:"thread"`
	Reply       *string  `json:"reply"`
	ThreadID    string   `json:"thread_id"`
	ReplyID     *string  `json:"reply_id"`
	UploadedBy  string   `json:"uploaded_by"`
	Name        string   `json:"name"`
	ContentType string   `json:"content_type"`
	SizeBytes   int64    `json:"size_bytes"`
	SHA256      string   `json:"sha256"`
	ScanStatus  string   `json:"scan_status"`
	DownloadURL *string  `json:"download_url"`
	ExpiresAt   ist.Time `json:"expires_at"`
	CreatedAt   ist.Time `json:"created_at"`
}

func (a AttachmentRecord) view(downloadURL *string, expiresAt *time.Time) AttachmentView {
	return AttachmentView{
		ID:          a.ID,
		Thread:      a.ThreadID,
		Reply:       a.ReplyID,
		ThreadID:    a.ThreadID,
		ReplyID:     a.ReplyID,
		UploadedBy:  a.UploadedBy,
		Name:        a.Name,
		ContentType: a.ContentType,
		SizeBytes:   a.SizeBytes,
		SHA256:      a.SHA256,
		ScanStatus:  a.ScanStatus,
		DownloadURL: downloadURL,
		ExpiresAt:   ist.OfPtr(expiresAt),
		CreatedAt:   ist.Of(a.CreatedAt),
	}
}

type NewThread struct {
	Type           string
	RunID          *string
	CourseID       *string
	OrgID          *string
	SubjectType    *string
	SubjectRef     *string
	Reason         *string
	TargetThreadID *string
	TargetReplyID  *string
	InfractionID   *string
	Audience       []string
	AuthorID       string
	Title          string
	Body           string
}

type NewInfraction struct {
	UserID     string
	RunID      *string
	CourseID   *string
	OrgID      *string
	ReportID   *string
	Reason     string
	Body       string
	RecordedBy string
}

type ThreadFilter struct {
	Type             string
	RunID            string
	CourseID         string
	OrgID            string
	Status           string
	Statuses         []string
	AuthorID         string
	AssigneeID       string
	Unassigned       bool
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
	// Sort is "-last_activity_at" (default), "due_at", or "-created_at".
	Sort string
	// CallerID and VisibleRunIDs let ListThreads narrow before RLS evaluation.
	// NarrowRuns should be true only when the caller holds no course/org/platform grants.
	CallerID      string
	NarrowRuns    bool
	VisibleRunIDs []string
	Limit         int
	AfterTime     *time.Time
	AfterID       string
}

type InfractionFilter struct {
	UserID    string
	RunID     string
	Status    string
	Limit     int
	AfterTime *time.Time
	AfterID   string
}

type ListFilter struct {
	Limit     int
	AfterTime *time.Time
	AfterID   string
}

type NewAttachment struct {
	ID          string
	ThreadID    string
	ReplyID     *string
	UploadedBy  string
	Name        string
	ContentType string
	SizeBytes   int64
	StorageKey  string
	SHA256      string
}

// Store is the database boundary owned jointly with pgdb (src/forum).
type Store interface {
	Ping(ctx context.Context) error
	ListThreadTypes(ctx context.Context) ([]ThreadType, error)
	WithTx(ctx context.Context, userID string, grants []Grant, fn func(Tx) error) error
	EraseUser(ctx context.Context, userID string) error
}

// Tx provides RLS-scoped operations inside a single caller transaction.
type Tx interface {
	UpsertUser(ctx context.Context, userID, displayName string) error
	GetUserNames(ctx context.Context, ids []string) (map[string]string, error)

	CreateThread(ctx context.Context, in NewThread) (ThreadRecord, error)
	GetThread(ctx context.Context, ident string) (ThreadRecord, error)
	// The Lock methods read a row and lock it until the transaction ends. They
	// return pgx.ErrNoRows also for a row the caller may see but not change.
	LockThread(ctx context.Context, id string) (ThreadRecord, error)
	GetReportedPost(ctx context.Context, reportID string) (*ReportedPostRecord, error)
	ListThreads(ctx context.Context, f ThreadFilter) ([]ThreadRecord, error)
	UpdateThread(ctx context.Context, id string, title, body *string) (ThreadRecord, error)
	SetThreadStatus(ctx context.Context, id, status string, resolution *string) (ThreadRecord, error)
	AssignThread(ctx context.Context, id string, assignee *string) (ThreadRecord, error)
	SetParticipants(ctx context.Context, id string, users []string) (ThreadRecord, error)
	ListEvents(ctx context.Context, threadID string, f ListFilter) ([]EventRecord, error)

	ListReplies(ctx context.Context, threadID string, f ListFilter) ([]ReplyRecord, error)
	GetReply(ctx context.Context, id string) (ReplyRecord, error)
	LockReply(ctx context.Context, id string) (ReplyRecord, error)
	CreateReply(ctx context.Context, threadID, authorID string, internal bool, body string) (ReplyRecord, error)
	UpdateReply(ctx context.Context, id, body string) (ReplyRecord, error)
	SetReplyStatus(ctx context.Context, id, status string) (ReplyRecord, error)

	CreateInfraction(ctx context.Context, in NewInfraction) (InfractionRecord, error)
	GetInfraction(ctx context.Context, ident string) (InfractionRecord, error)
	LockInfraction(ctx context.Context, id string) (InfractionRecord, error)
	ListInfractions(ctx context.Context, f InfractionFilter) ([]InfractionRecord, error)
	OverturnInfraction(ctx context.Context, id string) (InfractionRecord, error)

	CreateAttachment(ctx context.Context, in NewAttachment) (AttachmentRecord, error)
	GetAttachment(ctx context.Context, id string) (AttachmentRecord, error)
	ListAttachments(ctx context.Context, threadID string) ([]AttachmentRecord, error)
}

// PGStore implements Store on PostgreSQL using the schema in pgdb/src/forum.
// Pool must connect as a member of forum_app. ErasurePool (when supplied) may
// connect as a member of forum_worker; both roles may call forum_erase_user when
// forum.user_id is unset.
type PGStore struct {
	Pool        *pgxpool.Pool
	ErasurePool *pgxpool.Pool
}

func NewPGStore(pool, erasurePool *pgxpool.Pool) *PGStore {
	return &PGStore{Pool: pool, ErasurePool: erasurePool}
}

func (p *PGStore) Ping(ctx context.Context) error {
	if p.Pool == nil {
		return fmt.Errorf("database pool is not configured")
	}
	return p.Pool.Ping(ctx)
}

func (p *PGStore) ListThreadTypes(ctx context.Context) ([]ThreadType, error) {
	rows, err := p.Pool.Query(ctx, `SELECT type, title, ref_prefix, run_required, visibility, statuses, edit_minutes, ack_hours, due_days FROM thread_type ORDER BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ThreadType{}
	for rows.Next() {
		var t ThreadType
		if err := rows.Scan(&t.Type, &t.Title, &t.RefPrefix, &t.RunRequired, &t.Visibility, &t.Statuses, &t.EditMinutes, &t.AckHours, &t.DueDays); err != nil {
			return nil, err
		}
		items = append(items, t)
	}
	return items, rows.Err()
}

func (p *PGStore) WithTx(ctx context.Context, userID string, grants []Grant, fn func(Tx) error) error {
	if grants == nil {
		grants = []Grant{}
	}
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	raw, err := json.Marshal(grants)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('forum.user_id', $1, true), set_config('forum.grants', $2, true)`, userID, string(raw)); err != nil {
		return err
	}
	if err = fn(&pgTx{tx: tx}); err != nil {
		return err
	}
	err = tx.Commit(ctx)
	// The same rule as in Core: when the connection is lost during a commit, nobody can
	// tell if the work was saved, so the Idempotency-Key has to be kept.
	if !db.NotSaved(err) {
		markSaved(ctx)
	}
	return err
}

func (p *PGStore) EraseUser(ctx context.Context, userID string) error {
	pool := p.ErasurePool
	if pool == nil {
		pool = p.Pool
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('forum.user_id', '', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT forum_erase_user($1::uuid)`, userID)
		return err
	})
}

type pgTx struct{ tx pgx.Tx }

const threadColumns = `id::text, ref, type, run_id::text, course_id::text, org_id::text,
 subject_type, subject_ref, reason, target_thread_id::text, target_reply_id::text,
 infraction_id::text, audience::text[], excluded_id::text, author_id::text, participants::text[],
 title, body, status, assignee_id::text, ack_due_at, due_at, acknowledged_at, resolution,
 resolved_by::text, resolved_at, closed_at, edited_at, last_activity_at, created_at, updated_at,
 (SELECT count(*)::int FROM reply r WHERE r.thread_id = thread.id)`

func scanThreadRecord(row pgx.Row) (ThreadRecord, error) {
	var out ThreadRecord
	err := row.Scan(
		&out.ID, &out.Ref, &out.Type, &out.RunID, &out.CourseID, &out.OrgID,
		&out.SubjectType, &out.SubjectRef, &out.Reason, &out.TargetThreadID, &out.TargetReplyID,
		&out.InfractionID, &out.Audience, &out.ExcludedID, &out.AuthorID, &out.Participants,
		&out.Title, &out.Body, &out.Status, &out.AssigneeID, &out.AckDueAt, &out.DueAt,
		&out.AcknowledgedAt, &out.Resolution, &out.ResolvedBy, &out.ResolvedAt, &out.ClosedAt,
		&out.EditedAt, &out.LastActivityAt, &out.CreatedAt, &out.UpdatedAt, &out.ReplyCount,
	)
	if out.Participants == nil {
		out.Participants = []string{}
	}
	if out.Audience == nil {
		out.Audience = []string{}
	}
	return out, err
}

const replyColumns = `id::text, thread_id::text, author_id::text, internal, status, body, edited_at, created_at, updated_at`

func scanReplyRecord(row pgx.Row) (ReplyRecord, error) {
	var out ReplyRecord
	err := row.Scan(&out.ID, &out.ThreadID, &out.AuthorID, &out.Internal, &out.Status, &out.Body, &out.EditedAt, &out.CreatedAt, &out.UpdatedAt)
	return out, err
}

const infractionColumns = `id::text, ref, user_id::text, run_id::text, course_id::text, org_id::text,
 report_id::text, reason, body, recorded_by::text, status, overturned_by::text, overturned_at, created_at, updated_at`

func scanInfractionRecord(row pgx.Row) (InfractionRecord, error) {
	var out InfractionRecord
	err := row.Scan(
		&out.ID, &out.Ref, &out.UserID, &out.RunID, &out.CourseID, &out.OrgID,
		&out.ReportID, &out.Reason, &out.Body, &out.RecordedBy, &out.Status,
		&out.OverturnedBy, &out.OverturnedAt, &out.CreatedAt, &out.UpdatedAt,
	)
	return out, err
}

const attachmentColumns = `id::text, thread_id::text, reply_id::text, uploaded_by::text, name, content_type, size_bytes, storage_key, sha256, scan_status, created_at`

func scanAttachmentRecord(row pgx.Row) (AttachmentRecord, error) {
	var out AttachmentRecord
	err := row.Scan(&out.ID, &out.ThreadID, &out.ReplyID, &out.UploadedBy, &out.Name, &out.ContentType, &out.SizeBytes, &out.StorageKey, &out.SHA256, &out.ScanStatus, &out.CreatedAt)
	return out, err
}

func (t *pgTx) UpsertUser(ctx context.Context, userID, displayName string) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO forum_user(user_id, display_name)
		VALUES ($1::uuid, $2)
		ON CONFLICT (user_id) DO UPDATE SET display_name = EXCLUDED.display_name, synced_at = now()
		WHERE forum_user.erased_at IS NULL`, userID, displayName)
	return err
}

func (t *pgTx) GetUserNames(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := t.tx.Query(ctx, `SELECT user_id::text, display_name FROM forum_user WHERE user_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (t *pgTx) CreateThread(ctx context.Context, in NewThread) (ThreadRecord, error) {
	aud := in.Audience
	if aud == nil {
		aud = []string{}
	}
	return scanThreadRecord(t.tx.QueryRow(ctx, `INSERT INTO thread
		(type, run_id, course_id, org_id, subject_type, subject_ref, reason,
		 target_thread_id, target_reply_id, infraction_id, audience, author_id, title, body)
		VALUES ($1,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,$8::uuid,$9::uuid,$10::uuid,$11::uuid[],$12::uuid,$13,$14)
		RETURNING `+threadColumns,
		in.Type, in.RunID, in.CourseID, in.OrgID, in.SubjectType, in.SubjectRef, in.Reason,
		in.TargetThreadID, in.TargetReplyID, in.InfractionID, aud, in.AuthorID, in.Title, in.Body))
}

func (t *pgTx) GetThread(ctx context.Context, ident string) (ThreadRecord, error) {
	if isUUID(ident) {
		return scanThreadRecord(t.tx.QueryRow(ctx, `SELECT `+threadColumns+` FROM thread WHERE id = $1::uuid`, ident))
	}
	return scanThreadRecord(t.tx.QueryRow(ctx, `SELECT `+threadColumns+` FROM thread WHERE ref = $1`, ident))
}

// LockThread takes NO KEY UPDATE, the lock that the UPDATE after it takes anyway.
func (t *pgTx) LockThread(ctx context.Context, id string) (ThreadRecord, error) {
	return scanThreadRecord(t.tx.QueryRow(ctx, `SELECT `+threadColumns+` FROM thread WHERE id = $1::uuid FOR NO KEY UPDATE`, id))
}

func (t *pgTx) GetReportedPost(ctx context.Context, reportID string) (*ReportedPostRecord, error) {
	var out ReportedPostRecord
	err := t.tx.QueryRow(ctx, `SELECT report_id::text, author_id::text, title, body, posted_at, edited_at, created_at
		FROM reported_post WHERE report_id = $1::uuid`, reportID).
		Scan(&out.ReportID, &out.AuthorID, &out.Title, &out.Body, &out.PostedAt, &out.EditedAt, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (t *pgTx) ListThreads(ctx context.Context, f ThreadFilter) ([]ThreadRecord, error) {
	args := []any{f.Type, f.Query}
	where := `($1 = '' OR type = $1)
		AND ($2 = '' OR search @@ plainto_tsquery('simple', $2))`
	if f.RunID != "" {
		args = append(args, f.RunID)
		where += fmt.Sprintf(` AND run_id = $%d::uuid`, len(args))
	}
	if f.CourseID != "" {
		args = append(args, f.CourseID)
		where += fmt.Sprintf(` AND course_id = $%d::uuid`, len(args))
	}
	if f.OrgID != "" {
		args = append(args, f.OrgID)
		where += fmt.Sprintf(` AND org_id = $%d::uuid`, len(args))
	}
	if len(f.Statuses) > 0 {
		args = append(args, f.Statuses)
		where += fmt.Sprintf(` AND status = ANY($%d::text[])`, len(args))
	} else if f.Status != "" {
		args = append(args, f.Status)
		where += fmt.Sprintf(` AND status = $%d`, len(args))
	}
	if f.AuthorID != "" {
		args = append(args, f.AuthorID)
		where += fmt.Sprintf(` AND author_id = $%d::uuid`, len(args))
	} else if f.Mine && f.CallerID != "" {
		args = append(args, f.CallerID)
		where += fmt.Sprintf(` AND author_id = $%d::uuid`, len(args))
	}
	if f.Unassigned {
		where += ` AND assignee_id IS NULL`
	} else if f.AssigneeID != "" {
		args = append(args, f.AssigneeID)
		where += fmt.Sprintf(` AND assignee_id = $%d::uuid`, len(args))
	} else if f.AssignedToMe && f.CallerID != "" {
		args = append(args, f.CallerID)
		where += fmt.Sprintf(` AND assignee_id = $%d::uuid`, len(args))
	}
	if f.Overdue {
		where += ` AND closed_at IS NULL AND due_at IS NOT NULL AND due_at < now()`
	}
	if f.CreatedFrom != nil {
		args = append(args, *f.CreatedFrom)
		where += fmt.Sprintf(` AND created_at >= $%d`, len(args))
	}
	if f.CreatedTo != nil {
		args = append(args, *f.CreatedTo)
		where += fmt.Sprintf(` AND created_at <= $%d`, len(args))
	}
	if f.DueFrom != nil {
		args = append(args, *f.DueFrom)
		where += fmt.Sprintf(` AND due_at >= $%d`, len(args))
	}
	if f.DueTo != nil {
		args = append(args, *f.DueTo)
		where += fmt.Sprintf(` AND due_at <= $%d`, len(args))
	}
	if f.LastActivityFrom != nil {
		args = append(args, *f.LastActivityFrom)
		where += fmt.Sprintf(` AND last_activity_at >= $%d`, len(args))
	}
	if f.LastActivityTo != nil {
		args = append(args, *f.LastActivityTo)
		where += fmt.Sprintf(` AND last_activity_at <= $%d`, len(args))
	}
	if f.NarrowRuns && f.CallerID != "" && f.RunID == "" && !f.Mine && f.AuthorID == "" && !f.AssignedToMe && f.AssigneeID == "" {
		runs := f.VisibleRunIDs
		if runs == nil {
			runs = []string{}
		}
		args = append(args, runs, f.CallerID)
		rp, cp := len(args)-1, len(args)
		where += fmt.Sprintf(` AND (run_id = ANY($%d::uuid[]) OR author_id = $%d::uuid OR $%d::uuid = ANY(participants) OR $%d::uuid = ANY(audience))`, rp, cp, cp, cp)
	}
	orderBy := `last_activity_at DESC, id DESC`
	switch f.Sort {
	case "due_at":
		where += ` AND due_at IS NOT NULL`
		orderBy = `due_at ASC, id ASC`
		if f.AfterTime != nil && f.AfterID != "" {
			args = append(args, *f.AfterTime, f.AfterID)
			where += fmt.Sprintf(` AND (due_at, id) > ($%d, $%d::uuid)`, len(args)-1, len(args))
		}
	case "-created_at":
		orderBy = `created_at DESC, id DESC`
		if f.AfterTime != nil && f.AfterID != "" {
			args = append(args, *f.AfterTime, f.AfterID)
			where += fmt.Sprintf(` AND (created_at, id) < ($%d, $%d::uuid)`, len(args)-1, len(args))
		}
	default:
		if f.AfterTime != nil && f.AfterID != "" {
			args = append(args, *f.AfterTime, f.AfterID)
			where += fmt.Sprintf(` AND (last_activity_at, id) < ($%d, $%d::uuid)`, len(args)-1, len(args))
		}
	}
	args = append(args, f.Limit)
	limitPos := fmt.Sprintf("$%d", len(args))
	rows, err := t.tx.Query(ctx, `SELECT `+threadColumns+` FROM thread
		WHERE `+where+`
		ORDER BY `+orderBy+`
		LIMIT `+limitPos, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ThreadRecord{}
	for rows.Next() {
		item, err := scanThreadRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (t *pgTx) UpdateThread(ctx context.Context, id string, title, body *string) (ThreadRecord, error) {
	return scanThreadRecord(t.tx.QueryRow(ctx, `UPDATE thread
		SET title = coalesce($2, title), body = coalesce($3, body)
		WHERE id = $1::uuid
		RETURNING `+threadColumns, id, title, body))
}

func (t *pgTx) SetThreadStatus(ctx context.Context, id, status string, resolution *string) (ThreadRecord, error) {
	return scanThreadRecord(t.tx.QueryRow(ctx, `UPDATE thread
		SET status = $2, resolution = $3
		WHERE id = $1::uuid
		RETURNING `+threadColumns, id, status, resolution))
}

func (t *pgTx) AssignThread(ctx context.Context, id string, assignee *string) (ThreadRecord, error) {
	return scanThreadRecord(t.tx.QueryRow(ctx, `UPDATE thread
		SET assignee_id = $2::uuid
		WHERE id = $1::uuid
		RETURNING `+threadColumns, id, assignee))
}

func (t *pgTx) SetParticipants(ctx context.Context, id string, users []string) (ThreadRecord, error) {
	return scanThreadRecord(t.tx.QueryRow(ctx, `UPDATE thread
		SET participants = $2::uuid[]
		WHERE id = $1::uuid
		RETURNING `+threadColumns, id, users))
}

func (t *pgTx) ListEvents(ctx context.Context, threadID string, f ListFilter) ([]EventRecord, error) {
	args := []any{threadID}
	where := `thread_id = $1::uuid`
	if f.AfterTime != nil && f.AfterID != "" {
		where += ` AND (at, id) > ($2, $3::uuid)`
		args = append(args, *f.AfterTime, f.AfterID)
	}
	args = append(args, f.Limit)
	limitPos := fmt.Sprintf("$%d", len(args))
	rows, err := t.tx.Query(ctx, `SELECT id::text, thread_id::text, reply_id::text, actor_id::text, action, detail, at
		FROM thread_event
		WHERE `+where+`
		ORDER BY at ASC, id ASC
		LIMIT `+limitPos, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []EventRecord{}
	for rows.Next() {
		var e EventRecord
		if err := rows.Scan(&e.ID, &e.ThreadID, &e.ReplyID, &e.ActorID, &e.Action, &e.Detail, &e.At); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}

func (t *pgTx) ListReplies(ctx context.Context, threadID string, f ListFilter) ([]ReplyRecord, error) {
	args := []any{threadID}
	where := `thread_id = $1::uuid`
	if f.AfterTime != nil && f.AfterID != "" {
		where += ` AND (created_at, id) > ($2, $3::uuid)`
		args = append(args, *f.AfterTime, f.AfterID)
	}
	args = append(args, f.Limit)
	limitPos := fmt.Sprintf("$%d", len(args))
	rows, err := t.tx.Query(ctx, `SELECT `+replyColumns+` FROM reply
		WHERE `+where+`
		ORDER BY created_at ASC, id ASC
		LIMIT `+limitPos, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ReplyRecord{}
	for rows.Next() {
		r, err := scanReplyRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (t *pgTx) GetReply(ctx context.Context, id string) (ReplyRecord, error) {
	return scanReplyRecord(t.tx.QueryRow(ctx, `SELECT `+replyColumns+` FROM reply WHERE id = $1::uuid`, id))
}

func (t *pgTx) LockReply(ctx context.Context, id string) (ReplyRecord, error) {
	return scanReplyRecord(t.tx.QueryRow(ctx, `SELECT `+replyColumns+` FROM reply WHERE id = $1::uuid FOR NO KEY UPDATE`, id))
}

func (t *pgTx) CreateReply(ctx context.Context, threadID, authorID string, internal bool, body string) (ReplyRecord, error) {
	return scanReplyRecord(t.tx.QueryRow(ctx, `INSERT INTO reply (thread_id, author_id, internal, body)
		VALUES ($1::uuid, $2::uuid, $3, $4)
		RETURNING `+replyColumns, threadID, authorID, internal, body))
}

func (t *pgTx) UpdateReply(ctx context.Context, id, body string) (ReplyRecord, error) {
	return scanReplyRecord(t.tx.QueryRow(ctx, `UPDATE reply
		SET body = $2
		WHERE id = $1::uuid
		RETURNING `+replyColumns, id, body))
}

func (t *pgTx) SetReplyStatus(ctx context.Context, id, status string) (ReplyRecord, error) {
	return scanReplyRecord(t.tx.QueryRow(ctx, `UPDATE reply
		SET status = $2
		WHERE id = $1::uuid
		RETURNING `+replyColumns, id, status))
}

func (t *pgTx) CreateInfraction(ctx context.Context, in NewInfraction) (InfractionRecord, error) {
	return scanInfractionRecord(t.tx.QueryRow(ctx, `INSERT INTO infraction
		(user_id, run_id, course_id, org_id, report_id, reason, body, recorded_by)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid, $6, $7, $8::uuid)
		RETURNING `+infractionColumns,
		in.UserID, in.RunID, in.CourseID, in.OrgID, in.ReportID, in.Reason, in.Body, in.RecordedBy))
}

func (t *pgTx) GetInfraction(ctx context.Context, ident string) (InfractionRecord, error) {
	if isUUID(ident) {
		return scanInfractionRecord(t.tx.QueryRow(ctx, `SELECT `+infractionColumns+` FROM infraction WHERE id = $1::uuid`, ident))
	}
	return scanInfractionRecord(t.tx.QueryRow(ctx, `SELECT `+infractionColumns+` FROM infraction WHERE ref = $1`, ident))
}

func (t *pgTx) LockInfraction(ctx context.Context, id string) (InfractionRecord, error) {
	return scanInfractionRecord(t.tx.QueryRow(ctx, `SELECT `+infractionColumns+` FROM infraction WHERE id = $1::uuid FOR NO KEY UPDATE`, id))
}

func (t *pgTx) ListInfractions(ctx context.Context, f InfractionFilter) ([]InfractionRecord, error) {
	args := []any{f.Status}
	where := `($1 = '' OR status = $1)`
	if f.UserID != "" {
		args = append(args, f.UserID)
		where += fmt.Sprintf(` AND user_id = $%d::uuid`, len(args))
	}
	if f.RunID != "" {
		args = append(args, f.RunID)
		where += fmt.Sprintf(` AND run_id = $%d::uuid`, len(args))
	}
	if f.AfterTime != nil && f.AfterID != "" {
		args = append(args, *f.AfterTime, f.AfterID)
		where += fmt.Sprintf(` AND (created_at, id) < ($%d, $%d::uuid)`, len(args)-1, len(args))
	}
	args = append(args, f.Limit)
	limitPos := fmt.Sprintf("$%d", len(args))
	rows, err := t.tx.Query(ctx, `SELECT `+infractionColumns+` FROM infraction
		WHERE `+where+`
		ORDER BY created_at DESC, id DESC
		LIMIT `+limitPos, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []InfractionRecord{}
	for rows.Next() {
		rec, err := scanInfractionRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, rec)
	}
	return items, rows.Err()
}

func (t *pgTx) OverturnInfraction(ctx context.Context, id string) (InfractionRecord, error) {
	return scanInfractionRecord(t.tx.QueryRow(ctx, `UPDATE infraction
		SET status = 'overturned'
		WHERE id = $1::uuid
		RETURNING `+infractionColumns, id))
}

func (t *pgTx) CreateAttachment(ctx context.Context, in NewAttachment) (AttachmentRecord, error) {
	return scanAttachmentRecord(t.tx.QueryRow(ctx, `INSERT INTO attachment
		(id, thread_id, reply_id, uploaded_by, name, content_type, size_bytes, storage_key, sha256)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8, $9)
		RETURNING `+attachmentColumns,
		in.ID, in.ThreadID, in.ReplyID, in.UploadedBy, in.Name, in.ContentType, in.SizeBytes, in.StorageKey, in.SHA256))
}

func (t *pgTx) GetAttachment(ctx context.Context, id string) (AttachmentRecord, error) {
	return scanAttachmentRecord(t.tx.QueryRow(ctx, `SELECT `+attachmentColumns+` FROM attachment WHERE id = $1::uuid`, id))
}

func (t *pgTx) ListAttachments(ctx context.Context, threadID string) ([]AttachmentRecord, error) {
	rows, err := t.tx.Query(ctx, `SELECT `+attachmentColumns+` FROM attachment WHERE thread_id = $1::uuid ORDER BY created_at ASC, id ASC`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AttachmentRecord{}
	for rows.Next() {
		a, err := scanAttachmentRecord(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}
