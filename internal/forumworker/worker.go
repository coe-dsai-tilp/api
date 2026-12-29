// Package forumworker sends the forum's outbox (Notices to Core, and the names of
// files to delete) and runs the hourly clean-up. It works on the forum database of
// pgdb (src/forum), whose docs/forum/data-model.md, "For the worker", is the contract.
package forumworker

import (
	"context"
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

// maxAttempts is after how many tries forum_outbox_done gives a message up.
const maxAttempts = 10

// batchTime is how long one batch may take. A taken message comes back after a
// minute, so what is left of the batch then goes to the next one that takes it.
const batchTime = 45 * time.Second

// Message is one taken row of the outbox.
type Message struct {
	ID       string // also the Idempotency-Key of its Notice
	Kind     string
	UserID   *string // nil: for everyone who holds payload.permission, or a file
	Ref      *string
	Payload  json.RawMessage
	Attempts int // with this one
}

// Audience is everyone who holds Permission at this place, except ExcludedID.
type Audience struct {
	Permission string  `json:"permission"`
	RunID      *string `json:"run_id"`
	CourseID   *string `json:"course_id"`
	OrgID      *string `json:"org_id"`
	ExcludedID *string `json:"excluded_id"`
}

// DB is the forum database as the worker uses it. *PGDB satisfies it.
type DB interface {
	// Take returns up to limit messages that are due.
	Take(ctx context.Context, limit int) ([]Message, error)
	// Done ends a message, or with errText has it tried again later unless giveUp.
	// It returns false if another worker ended the message first.
	Done(ctx context.Context, id, errText string, giveUp bool) (bool, error)
	// FanOut ends m and adds a message for each of these Users, in one transaction.
	// It returns false, and adds nothing, if another worker ended m first.
	FanOut(ctx context.Context, m Message, users []string) (bool, error)
	// Cleanup deletes what is past its retention, and returns the number of threads.
	Cleanup(ctx context.Context) (int, error)
}

// ObjectDeleter deletes files. *forum.S3AttachmentStore satisfies it.
type ObjectDeleter interface {
	DeleteObject(ctx context.Context, key string) error
}

// Noticer sends Notices to Core. *forum.Core satisfies it.
type Noticer interface {
	SendNotice(ctx context.Context, idempotencyKey, userID, ref string) (forum.Notice, error)
}

// HolderLister asks Core who holds a permission at a place. *forum.Core satisfies it.
type HolderLister interface {
	PermissionHolders(ctx context.Context, permission string, runID, courseID, orgID *string) ([]string, error)
}

// AuthorLookup is an optional DB capability that looks up a thread's author_id
// by ref so broadcast report/grievance notices never notify the person who filed it.
// *PGDB satisfies it.
type AuthorLookup interface {
	ThreadAuthorByRef(ctx context.Context, ref string) (string, error)
}

// Config is how much and how often the worker works.
type Config struct {
	BatchSize       int
	PollInterval    time.Duration
	CleanupInterval time.Duration
}

// DefaultConfig is the Config without any settings.
func DefaultConfig() Config {
	return Config{BatchSize: 20, PollInterval: 5 * time.Second, CleanupInterval: time.Hour}
}

// Worker sends the outbox and cleans up. More than one at a time is fine.
type Worker struct {
	DB      DB
	Core    Noticer
	Holders HolderLister
	Storage ObjectDeleter // nil if no store is configured
	Cfg     Config
	Log     *slog.Logger
}

func (w *Worker) logger() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) cfg() Config {
	d := DefaultConfig()
	c := w.Cfg
	if c.BatchSize <= 0 {
		c.BatchSize = d.BatchSize
	}
	if c.PollInterval <= 0 {
		c.PollInterval = d.PollInterval
	}
	if c.CleanupInterval <= 0 {
		c.CleanupInterval = d.CleanupInterval
	}
	return c
}

// Run works until ctx ends. An error is logged, and the next pass tries again.
func (w *Worker) Run(ctx context.Context) error {
	cfg := w.cfg()
	poll := time.NewTicker(cfg.PollInterval)
	defer poll.Stop()
	var cleaned time.Time
	for ctx.Err() == nil {
		if time.Since(cleaned) >= cfg.CleanupInterval {
			cleaned = time.Now()
			if n, err := w.DB.Cleanup(ctx); err != nil {
				w.logErr(ctx, "clean-up failed", err)
			} else if n > 0 {
				w.logger().Info("cleaned up", "threads", n)
			}
		}
		n, err := w.ProcessOnce(ctx)
		if err != nil {
			w.logErr(ctx, "outbox pass failed", err)
		}
		if err == nil && n == cfg.BatchSize {
			continue // there may be more
		}
		select {
		case <-ctx.Done():
		case <-poll.C:
		}
	}
	return nil
}

func (w *Worker) logErr(ctx context.Context, msg string, err error) {
	if ctx.Err() == nil {
		w.logger().Error(msg, "err", err)
	}
}

// ProcessOnce takes one batch and handles it. It returns how many it handled.
func (w *Worker) ProcessOnce(ctx context.Context) (int, error) {
	msgs, err := w.DB.Take(ctx, w.cfg().BatchSize)
	if err != nil {
		return 0, err
	}
	end := time.Now().Add(batchTime)
	for i, m := range msgs {
		if ctx.Err() != nil || time.Now().After(end) {
			return i, nil // the rest comes back by itself
		}
		if err := w.process(ctx, m); err != nil {
			return i, err
		}
	}
	return len(msgs), nil
}

// errNoUse marks a message that no other try can send.
var errNoUse = errors.New("cannot be sent")

// process handles one message and records how it went. The error is that of the
// database: a message that failed is no error here.
func (w *Worker) process(ctx context.Context, m Message) error {
	var err error
	if m.Attempts > maxAttempts {
		// Every earlier try ended without a word, so the message may crash the worker.
		err = fmt.Errorf("%w: no try came to an end", errNoUse)
	} else {
		var ended bool
		if ended, err = w.handle(ctx, m); ended {
			return err
		}
	}
	if ctx.Err() != nil && err != nil {
		return nil // stopped halfway, which is no failure of the message
	}
	// Also when the worker is told to stop now: what was sent is recorded.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err == nil {
		_, err := w.DB.Done(dctx, m.ID, "", false)
		return err
	}
	giveUp := errors.Is(err, errNoUse) || errors.Is(err, forum.ErrCoreUserErased)
	log := w.logger().With("id", m.ID, "kind", m.Kind, "attempts", m.Attempts, "err", err)
	if giveUp || m.Attempts >= maxAttempts {
		log.Error("message given up")
	} else {
		log.Warn("message failed, will be tried again")
	}
	_, err = w.DB.Done(dctx, m.ID, short(err), giveUp)
	return err
}

// handle does what m asks for. ended says that the message is recorded already, and
// err is then that of the database.
func (w *Worker) handle(ctx context.Context, m Message) (ended bool, err error) {
	if m.Kind == "attachment.purge" {
		var p struct {
			StorageKey string `json:"storage_key"`
		}
		if json.Unmarshal(m.Payload, &p) != nil || p.StorageKey == "" {
			return false, fmt.Errorf("%w: no storage_key", errNoUse)
		}
		if w.Storage == nil {
			return false, errors.New("no attachment store is configured")
		}
		return false, w.Storage.DeleteObject(ctx, p.StorageKey)
	}
	if m.Ref == nil || *m.Ref == "" {
		return false, fmt.Errorf("%w: no ref", errNoUse)
	}
	if m.UserID != nil {
		// A 404 is tried again. Core answers it for a User it does not know, but also
		// for a wrong CORE_URL, which must not cost every waiting message.
		_, err := w.Core.SendNotice(ctx, m.ID, *m.UserID, *m.Ref)
		return false, err
	}

	var a Audience
	if json.Unmarshal(m.Payload, &a) != nil || a.Permission == "" {
		return false, fmt.Errorf("%w: neither user_id nor permission", errNoUse)
	}
	holders, err := w.Holders.PermissionHolders(ctx, a.Permission, a.RunID, a.CourseID, a.OrgID)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	if a.ExcludedID != nil {
		seen[strings.ToLower(*a.ExcludedID)] = true
	}
	if m.Kind == "thread.created" && (strings.HasPrefix(*m.Ref, "RPT-") || strings.HasPrefix(*m.Ref, "GRV-")) {
		if al, ok := w.DB.(AuthorLookup); ok {
			if authorID, err := al.ThreadAuthorByRef(ctx, *m.Ref); err == nil && authorID != "" {
				seen[strings.ToLower(authorID)] = true
			}
		}
	}
	var users []string
	for _, id := range holders {
		if id = strings.ToLower(id); !seen[id] {
			seen[id] = true
			users = append(users, id)
		}
	}
	if len(users) == 0 {
		return false, errors.New("nobody else holds " + a.Permission)
	}
	_, err = w.DB.FanOut(ctx, m, users)
	return true, err
}

// short is the text of err for last_error.
func short(err error) string {
	r := []rune(strings.ToValidUTF8(err.Error(), "?"))
	return string(r[:min(len(r), 300)])
}

// PGDB is the forum database. Its connections must have the role forum_worker.
type PGDB struct {
	Pool *pgxpool.Pool
}

// Take calls forum_outbox_take.
func (p *PGDB) Take(ctx context.Context, limit int) ([]Message, error) {
	rows, err := p.Pool.Query(ctx, `SELECT id::text, kind, user_id::text, ref, payload, attempts FROM forum_outbox_take($1)`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
}

const outboxDone = `SELECT forum_outbox_done($1::uuid, nullif($2, ''), $3)`

// Done calls forum_outbox_done.
func (p *PGDB) Done(ctx context.Context, id, errText string, giveUp bool) (first bool, err error) {
	err = p.Pool.QueryRow(ctx, outboxDone, id, errText, giveUp).Scan(&first)
	return first, err
}

// FanOut ends m first, so that of two workers with the same message only one adds rows.
func (p *PGDB) FanOut(ctx context.Context, m Message, users []string) (first bool, err error) {
	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, outboxDone, m.ID, "", false).Scan(&first); err != nil || !first {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO outbox (kind, ref, user_id) SELECT $1, $2, unnest($3::text[])::uuid`, m.Kind, m.Ref, users)
		return err
	})
	return first && err == nil, err
}

// ThreadAuthorByRef looks up the author_id of a thread by its ref so broadcast
// report/grievance notices exclude the person who filed it.
func (p *PGDB) ThreadAuthorByRef(ctx context.Context, ref string) (authorID string, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT author_id::text FROM thread WHERE ref = $1`, ref).Scan(&authorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return authorID, err
}

// Cleanup calls forum_cleanup.
func (p *PGDB) Cleanup(ctx context.Context) (n int, err error) {
	err = p.Pool.QueryRow(ctx, `SELECT forum_cleanup()`).Scan(&n)
	return n, err
}
