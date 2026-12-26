// Package forumworker processes the forum outbox (sending Core Notices and
// purging deleted attachment objects) and runs scheduled retention cleanup.
// It must run under the forum_worker role, never the table owner or forum_app.
package forumworker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/forum"
)

// OutboxItem is one claimed row from the forum outbox table.
type OutboxItem struct {
	ID             string
	Kind           string
	ThreadID       *string
	Payload        json.RawMessage
	Attempts       int
	IdempotencyKey string
}

// ThreadTargets holds the people and ref associated with an outbox thread.
type ThreadTargets struct {
	Ref          string
	AuthorID     string
	Participants []string
	AssigneeID   *string
}

// DB abstracts the worker's PostgreSQL operations for testing and production.
type DB interface {
	ClaimOutbox(ctx context.Context, limit int, maxAttempts int, lockLease time.Duration) ([]OutboxItem, error)
	GetThreadTargets(ctx context.Context, threadID string) (ThreadTargets, error)
	MarkSent(ctx context.Context, id string) error
	MarkFailed(ctx context.Context, id string, attempts int, nextAttemptAt time.Time, errText string) error
	CleanupExpired(ctx context.Context) (int, error)
}

// ObjectDeleter removes purged attachment files from object storage.
type ObjectDeleter interface {
	DeleteObject(ctx context.Context, key string) error
}

// Noticer sends forum Notices to Core. *forum.Core satisfies this interface.
type Noticer interface {
	SendNotice(ctx context.Context, idempotencyKey, userID, ref string) (forum.Notice, error)
}

// Config controls polling, retry, backoff, and cleanup intervals.
type Config struct {
	BatchSize       int
	MaxAttempts     int
	PollInterval    time.Duration
	CleanupInterval time.Duration
	LockLease       time.Duration
	BaseBackoff     time.Duration
	MaxBackoff      time.Duration
}

func DefaultConfig() Config {
	return Config{
		BatchSize:       20,
		MaxAttempts:     8,
		PollInterval:    5 * time.Second,
		CleanupInterval: time.Hour,
		LockLease:       2 * time.Minute,
		BaseBackoff:     5 * time.Second,
		MaxBackoff:      15 * time.Minute,
	}
}

// Worker processes outbox rows and runs retention cleanup.
type Worker struct {
	DB      DB
	Core    Noticer
	Storage ObjectDeleter
	Cfg     Config
	Log     *slog.Logger
	Now     func() time.Time
}

func (w *Worker) cfg() Config {
	c := w.Cfg
	d := DefaultConfig()
	if c.BatchSize <= 0 {
		c.BatchSize = d.BatchSize
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = d.MaxAttempts
	}
	if c.PollInterval <= 0 {
		c.PollInterval = d.PollInterval
	}
	if c.CleanupInterval <= 0 {
		c.CleanupInterval = d.CleanupInterval
	}
	if c.LockLease <= 0 {
		c.LockLease = d.LockLease
	}
	if c.BaseBackoff <= 0 {
		c.BaseBackoff = d.BaseBackoff
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = d.MaxBackoff
	}
	return c
}

func (w *Worker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// Run loops until ctx is cancelled, draining outbox rows and running periodic cleanup.
func (w *Worker) Run(ctx context.Context) error {
	cfg := w.cfg()
	poll := time.NewTicker(cfg.PollInterval)
	defer poll.Stop()
	cleanup := time.NewTicker(cfg.CleanupInterval)
	defer cleanup.Stop()

	for {
		if _, err := w.ProcessOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
			w.log().ErrorContext(ctx, "outbox pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-cleanup.C:
			if n, err := w.DB.CleanupExpired(ctx); err != nil {
				w.log().ErrorContext(ctx, "retention cleanup failed", "err", err)
			} else if n > 0 {
				w.log().InfoContext(ctx, "retention cleanup completed", "deleted_threads", n)
			}
		case <-poll.C:
		}
	}
}

// ProcessOnce claims and handles one batch of pending outbox rows.
func (w *Worker) ProcessOnce(ctx context.Context) (processed int, err error) {
	cfg := w.cfg()
	items, err := w.DB.ClaimOutbox(ctx, cfg.BatchSize, cfg.MaxAttempts, cfg.LockLease)
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		processed++
		if err := w.handleItem(ctx, item); err != nil {
			attempts := item.Attempts + 1
			next := w.now().Add(Backoff(attempts, cfg.BaseBackoff, cfg.MaxBackoff))
			errText := redactErr(err)
			if attempts >= cfg.MaxAttempts {
				w.log().ErrorContext(ctx, "outbox item exhausted retries", "id", item.ID, "kind", item.Kind, "attempts", attempts, "err", errText)
			} else {
				w.log().WarnContext(ctx, "outbox item failed; scheduled retry", "id", item.ID, "kind", item.Kind, "attempts", attempts, "next_attempt_at", next, "err", errText)
			}
			if markErr := w.DB.MarkFailed(ctx, item.ID, attempts, next, errText); markErr != nil {
				w.log().ErrorContext(ctx, "failed to record outbox retry", "id", item.ID, "err", markErr)
			}
			continue
		}
		if err := w.DB.MarkSent(ctx, item.ID); err != nil {
			w.log().ErrorContext(ctx, "failed to mark outbox item sent", "id", item.ID, "err", err)
		}
	}
	return processed, nil
}

func (w *Worker) handleItem(ctx context.Context, item OutboxItem) error {
	if item.Kind == "attachment.purge" {
		if w.Storage == nil {
			return errors.New("attachment storage is not configured for purge")
		}
		var payload struct {
			StorageKey string `json:"storage_key"`
		}
		if err := json.Unmarshal(item.Payload, &payload); err != nil || strings.TrimSpace(payload.StorageKey) == "" {
			return errors.New("attachment.purge payload missing storage_key")
		}
		return w.Storage.DeleteObject(ctx, payload.StorageKey)
	}
	if w.Core == nil {
		return errors.New("core client is not configured")
	}
	if item.ThreadID == nil || *item.ThreadID == "" {
		return errors.New("thread outbox event missing thread_id")
	}
	targets, err := w.DB.GetThreadTargets(ctx, *item.ThreadID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Thread was deleted/cleaned up before notification could be sent.
			return nil
		}
		return err
	}
	recipients := RecipientsFor(item.Kind, item.Payload, targets)
	for _, userID := range recipients {
		key := RecipientIdempotencyKey(item.IdempotencyKey, userID)
		if _, err := w.Core.SendNotice(ctx, key, userID, targets.Ref); err != nil {
			var ce *forum.CoreError
			if errors.As(err, &ce) && ce.Status == 404 {
				// User was erased or removed in Core; skip so other recipients still receive Notices.
				continue
			}
			return err
		}
	}
	return nil
}

// RecipientsFor derives the deduplicated list of user IDs to notify.
// It never includes the actor who triggered a reply or status change.
func RecipientsFor(kind string, raw json.RawMessage, t ThreadTargets) []string {
	var p struct {
		By string `json:"by"`
		To string `json:"to"`
	}
	_ = json.Unmarshal(raw, &p)

	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}

	switch kind {
	case "thread.created":
		if t.AssigneeID != nil {
			add(*t.AssigneeID)
		}
	case "thread.assigned":
		add(p.To)
	case "thread.status":
		add(t.AuthorID)
		for _, part := range t.Participants {
			add(part)
		}
		if t.AssigneeID != nil {
			add(*t.AssigneeID)
		}
	case "thread.reply":
		add(t.AuthorID)
		for _, part := range t.Participants {
			add(part)
		}
		if t.AssigneeID != nil {
			add(*t.AssigneeID)
		}
		if p.By != "" {
			by := strings.ToLower(strings.TrimSpace(p.By))
			filtered := out[:0]
			for _, id := range out {
				if id != by {
					filtered = append(filtered, id)
				}
			}
			out = filtered
		}
	}
	return out
}

// RecipientIdempotencyKey derives a deterministic UUID per (outboxKey, userID)
// so retrying a multi-recipient outbox item never duplicates delivered Notices.
func RecipientIdempotencyKey(outboxKey, userID string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(outboxKey) + ":" + strings.ToLower(userID)))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Backoff computes bounded exponential backoff for retry attempt n (>= 1).
func Backoff(attempt int, base, maxDelay time.Duration) time.Duration {
	if attempt <= 1 {
		return min(base, maxDelay)
	}
	d := base
	for i := 1; i < attempt; i++ {
		if d >= maxDelay/2 {
			return maxDelay
		}
		d *= 2
	}
	return min(d, maxDelay)
}

func redactErr(err error) string {
	s := err.Error()
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// PGDB implements DB on PostgreSQL using the forum_worker role.
type PGDB struct {
	Pool *pgxpool.Pool
}

func (p *PGDB) ClaimOutbox(ctx context.Context, limit, maxAttempts int, lockLease time.Duration) ([]OutboxItem, error) {
	secs := int(lockLease.Seconds())
	if secs < 1 {
		secs = 60
	}
	rows, err := p.Pool.Query(ctx, `
		WITH picked AS (
			SELECT id
			  FROM outbox
			 WHERE sent_at IS NULL
			   AND attempts < $2
			   AND next_attempt_at <= now()
			   AND (locked_at IS NULL OR locked_at < now() - make_interval(secs => $3))
			 ORDER BY next_attempt_at ASC, created_at ASC
			 LIMIT $1
			 FOR UPDATE SKIP LOCKED
		)
		UPDATE outbox o
		   SET locked_at = now()
		  FROM picked
		 WHERE o.id = picked.id
		RETURNING o.id::text, o.kind, o.thread_id::text, o.payload, o.attempts, o.idempotency_key::text`,
		limit, maxAttempts, secs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []OutboxItem
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.Kind, &it.ThreadID, &it.Payload, &it.Attempts, &it.IdempotencyKey); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (p *PGDB) GetThreadTargets(ctx context.Context, threadID string) (ThreadTargets, error) {
	var t ThreadTargets
	err := p.Pool.QueryRow(ctx, `
		SELECT ref, author_id::text, participants::text[], assignee_id::text
		  FROM thread
		 WHERE id = $1::uuid`, threadID).Scan(&t.Ref, &t.AuthorID, &t.Participants, &t.AssigneeID)
	return t, err
}

func (p *PGDB) MarkSent(ctx context.Context, id string) error {
	_, err := p.Pool.Exec(ctx, `UPDATE outbox SET sent_at = now(), locked_at = NULL, last_error = NULL WHERE id = $1::uuid`, id)
	return err
}

func (p *PGDB) MarkFailed(ctx context.Context, id string, attempts int, nextAttemptAt time.Time, errText string) error {
	_, err := p.Pool.Exec(ctx, `
		UPDATE outbox
		   SET attempts = $2, next_attempt_at = $3, locked_at = NULL, last_error = $4
		 WHERE id = $1::uuid`, id, attempts, nextAttemptAt, errText)
	return err
}

func (p *PGDB) CleanupExpired(ctx context.Context) (int, error) {
	var n int
	err := p.Pool.QueryRow(ctx, `SELECT forum_cleanup_expired()`).Scan(&n)
	return n, err
}
