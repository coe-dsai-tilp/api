package forum

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/ist"
)

// ThreadType is one row of thread_type.
type ThreadType struct {
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	RunRequired bool     `json:"run_required"`
	Visibility  string   `json:"visibility"`
	Statuses    []string `json:"statuses"`
	AckHours    *int     `json:"ack_hours"`
	DueDays     *int     `json:"due_days"`
}

// ThreadRecord is the internal representation of a row in thread.
type ThreadRecord struct {
	ID             string     `json:"id"`
	Ref            string     `json:"ref"`
	Type           string     `json:"type"`
	RunID          *string    `json:"run_id"`
	CourseID       *string    `json:"course_id"`
	OrgID          *string    `json:"org_id"`
	SubjectType    *string    `json:"subject_type"`
	SubjectRef     *string    `json:"subject_ref"`
	TargetThreadID *string    `json:"target_thread_id"`
	TargetReplyID  *string    `json:"target_reply_id"`
	Audience       *string    `json:"audience"`
	AuthorID       string     `json:"author_id"`
	AuthorName     string     `json:"author_name,omitempty"`
	Participants   []string   `json:"participants"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	Status         string     `json:"status"`
	AssigneeID     *string    `json:"assignee_id"`
	AssigneeName   *string    `json:"assignee_name,omitempty"`
	AckDueAt       *time.Time `json:"-"`
	DueAt          *time.Time `json:"-"`
	AcknowledgedAt *time.Time `json:"-"`
	Resolution     *string    `json:"resolution"`
	ResolvedBy     *string    `json:"resolved_by"`
	ResolvedAt     *time.Time `json:"-"`
	ClosedAt       *time.Time `json:"-"`
	EditedAt       *time.Time `json:"-"`
	LastActivityAt time.Time  `json:"-"`
	CreatedAt      time.Time  `json:"-"`
	UpdatedAt      time.Time  `json:"-"`
}

type ThreadView struct {
	ID             string   `json:"id"`
	Ref            string   `json:"ref"`
	Type           string   `json:"type"`
	RunID          *string  `json:"run_id"`
	CourseID       *string  `json:"course_id"`
	OrgID          *string  `json:"org_id"`
	SubjectType    *string  `json:"subject_type"`
	SubjectRef     *string  `json:"subject_ref"`
	TargetThreadID *string  `json:"target_thread_id"`
	TargetReplyID  *string  `json:"target_reply_id"`
	Audience       *string  `json:"audience"`
	AuthorID       string   `json:"author_id"`
	AuthorName     string   `json:"author_name,omitempty"`
	Participants   []string `json:"participants"`
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	Status         string   `json:"status"`
	AssigneeID     *string  `json:"assignee_id"`
	AssigneeName   *string  `json:"assignee_name,omitempty"`
	AckDueAt       ist.Time `json:"ack_due_at"`
	DueAt          ist.Time `json:"due_at"`
	AcknowledgedAt ist.Time `json:"acknowledged_at"`
	Resolution     *string  `json:"resolution"`
	ResolvedBy     *string  `json:"resolved_by"`
	ResolvedAt     ist.Time `json:"resolved_at"`
	ClosedAt       ist.Time `json:"closed_at"`
	EditedAt       ist.Time `json:"edited_at"`
	LastActivityAt ist.Time `json:"last_activity_at"`
	CreatedAt      ist.Time `json:"created_at"`
	UpdatedAt      ist.Time `json:"updated_at"`
}

func (r ThreadRecord) view() ThreadView {
	parts := r.Participants
	if parts == nil {
		parts = []string{}
	}
	return ThreadView{
		ID:             r.ID,
		Ref:            r.Ref,
		Type:           r.Type,
		RunID:          r.RunID,
		CourseID:       r.CourseID,
		OrgID:          r.OrgID,
		SubjectType:    r.SubjectType,
		SubjectRef:     r.SubjectRef,
		TargetThreadID: r.TargetThreadID,
		TargetReplyID:  r.TargetReplyID,
		Audience:       r.Audience,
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
	ID         string   `json:"id"`
	ThreadID   string   `json:"thread_id"`
	AuthorID   string   `json:"author_id"`
	AuthorName string   `json:"author_name,omitempty"`
	Internal   bool     `json:"internal"`
	Status     string   `json:"status"`
	Body       string   `json:"body"`
	EditedAt   ist.Time `json:"edited_at"`
	CreatedAt  ist.Time `json:"created_at"`
	UpdatedAt  ist.Time `json:"updated_at"`
}

func (r ReplyRecord) view() ReplyView {
	return ReplyView{
		ID:         r.ID,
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
	ActorID   *string         `json:"actor_id"`
	ActorName *string         `json:"actor_name,omitempty"`
	Action    string          `json:"action"`
	Detail    json.RawMessage `json:"detail"`
	At        time.Time       `json:"-"`
}

type EventView struct {
	ID        string          `json:"id"`
	ThreadID  string          `json:"thread_id"`
	ActorID   *string         `json:"actor_id"`
	ActorName *string         `json:"actor_name,omitempty"`
	Action    string          `json:"action"`
	Detail    json.RawMessage `json:"detail"`
	At        ist.Time        `json:"at"`
}

func (e EventRecord) view() EventView {
	detail := e.Detail
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	return EventView{
		ID:        e.ID,
		ThreadID:  e.ThreadID,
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
	TargetThreadID *string
	TargetReplyID  *string
	Audience       *string
	AuthorID       string
	Title          string
	Body           string
}

type ThreadFilter struct {
	Type      string
	RunID     string
	Status    string
	Query     string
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

// Store is the database boundary owned jointly with Person A.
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
	ListThreads(ctx context.Context, f ThreadFilter) ([]ThreadRecord, error)
	UpdateThread(ctx context.Context, id string, title, body *string) (ThreadRecord, error)
	SetThreadStatus(ctx context.Context, id, status string, resolution *string) (ThreadRecord, error)
	AssignThread(ctx context.Context, id string, assignee *string) (ThreadRecord, error)
	SetParticipants(ctx context.Context, id string, users []string) (ThreadRecord, error)
	ListEvents(ctx context.Context, threadID string, f ListFilter) ([]EventRecord, error)

	ListReplies(ctx context.Context, threadID string, f ListFilter) ([]ReplyRecord, error)
	GetReply(ctx context.Context, id string) (ReplyRecord, error)
	CreateReply(ctx context.Context, threadID, authorID string, internal bool, body string) (ReplyRecord, error)
	UpdateReply(ctx context.Context, id, body string) (ReplyRecord, error)
	SetReplyStatus(ctx context.Context, id, status string) (ReplyRecord, error)

	CreateAttachment(ctx context.Context, in NewAttachment) (AttachmentRecord, error)
	GetAttachment(ctx context.Context, id string) (AttachmentRecord, error)
	ListAttachments(ctx context.Context, threadID string) ([]AttachmentRecord, error)
}

// PGStore implements Store on PostgreSQL using the schema in api/forum/migrations.
// Pool must connect as a member of forum_app; ErasurePool (when supplied) must
// connect as a member of forum_worker because forum_anonymise_user is granted
// only to forum_worker.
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
	rows, err := p.Pool.Query(ctx, `SELECT type, title, run_required, visibility, statuses, ack_hours, due_days FROM thread_type ORDER BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ThreadType{}
	for rows.Next() {
		var t ThreadType
		if err := rows.Scan(&t.Type, &t.Title, &t.RunRequired, &t.Visibility, &t.Statuses, &t.AckHours, &t.DueDays); err != nil {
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
	return tx.Commit(ctx)
}

func (p *PGStore) EraseUser(ctx context.Context, userID string) error {
	pool := p.ErasurePool
	if pool == nil {
		pool = p.Pool
	}
	_, err := pool.Exec(ctx, `SELECT forum_anonymise_user($1::uuid)`, userID)
	return err
}

type pgTx struct{ tx pgx.Tx }

const threadColumns = `id::text, ref, type, run_id::text, course_id::text, org_id::text,
 subject_type, subject_ref, target_thread_id::text, target_reply_id::text, audience,
 author_id::text, participants::text[], title, body, status, assignee_id::text,
 ack_due_at, due_at, acknowledged_at, resolution, resolved_by::text, resolved_at,
 closed_at, edited_at, last_activity_at, created_at, updated_at`

func scanThreadRecord(row pgx.Row) (ThreadRecord, error) {
	var out ThreadRecord
	err := row.Scan(
		&out.ID, &out.Ref, &out.Type, &out.RunID, &out.CourseID, &out.OrgID,
		&out.SubjectType, &out.SubjectRef, &out.TargetThreadID, &out.TargetReplyID, &out.Audience,
		&out.AuthorID, &out.Participants, &out.Title, &out.Body, &out.Status, &out.AssigneeID,
		&out.AckDueAt, &out.DueAt, &out.AcknowledgedAt, &out.Resolution, &out.ResolvedBy, &out.ResolvedAt,
		&out.ClosedAt, &out.EditedAt, &out.LastActivityAt, &out.CreatedAt, &out.UpdatedAt,
	)
	if out.Participants == nil {
		out.Participants = []string{}
	}
	return out, err
}

const replyColumns = `id::text, thread_id::text, author_id::text, internal, status, body, edited_at, created_at, updated_at`

func scanReplyRecord(row pgx.Row) (ReplyRecord, error) {
	var out ReplyRecord
	err := row.Scan(&out.ID, &out.ThreadID, &out.AuthorID, &out.Internal, &out.Status, &out.Body, &out.EditedAt, &out.CreatedAt, &out.UpdatedAt)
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
	return scanThreadRecord(t.tx.QueryRow(ctx, `INSERT INTO thread
		(type, run_id, course_id, org_id, subject_type, subject_ref, target_thread_id,
		 target_reply_id, audience, author_id, title, body)
		VALUES ($1,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7::uuid,$8::uuid,$9,$10::uuid,$11,$12)
		RETURNING `+threadColumns,
		in.Type, in.RunID, in.CourseID, in.OrgID, in.SubjectType, in.SubjectRef,
		in.TargetThreadID, in.TargetReplyID, in.Audience, in.AuthorID, in.Title, in.Body))
}

func (t *pgTx) GetThread(ctx context.Context, ident string) (ThreadRecord, error) {
	if isUUID(ident) {
		return scanThreadRecord(t.tx.QueryRow(ctx, `SELECT `+threadColumns+` FROM thread WHERE id = $1::uuid`, ident))
	}
	return scanThreadRecord(t.tx.QueryRow(ctx, `SELECT `+threadColumns+` FROM thread WHERE ref = $1`, ident))
}

func (t *pgTx) ListThreads(ctx context.Context, f ThreadFilter) ([]ThreadRecord, error) {
	args := []any{f.Type, f.RunID, f.Status, f.Query}
	where := `($1 = '' OR type = $1)
		AND ($2 = '' OR run_id::text = $2)
		AND ($3 = '' OR status = $3)
		AND ($4 = '' OR search @@ plainto_tsquery('simple', $4))`
	if f.AfterTime != nil && f.AfterID != "" {
		where += ` AND (last_activity_at, id) < ($5, $6::uuid)`
		args = append(args, *f.AfterTime, f.AfterID)
	}
	args = append(args, f.Limit)
	limitPos := fmt.Sprintf("$%d", len(args))
	rows, err := t.tx.Query(ctx, `SELECT `+threadColumns+` FROM thread
		WHERE `+where+`
		ORDER BY last_activity_at DESC, id DESC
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
		SET status = $2, resolution = coalesce($3, resolution)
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
	rows, err := t.tx.Query(ctx, `SELECT id::text, thread_id::text, actor_id::text, action, detail, at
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
		if err := rows.Scan(&e.ID, &e.ThreadID, &e.ActorID, &e.Action, &e.Detail, &e.At); err != nil {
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

func (t *pgTx) CreateAttachment(ctx context.Context, in NewAttachment) (AttachmentRecord, error) {
	return scanAttachmentRecord(t.tx.QueryRow(ctx, `INSERT INTO attachment
		(id, thread_id, reply_id, uploaded_by, name, content_type, size_bytes, storage_key, sha256, scan_status)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8, $9, 'pending')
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
