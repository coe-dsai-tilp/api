// Package jobs writes and reads Job rows (commons docs/api.md section 3,
// Job). An endpoint that starts a Job inserts the row in its own
// transaction, with status queued. cmd/worker takes the kinds it has a
// handler for (worker.Queue); this package never runs a Job.
package jobs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
)

// Kinds that Core's job table accepts today (CHECK in
// commons src/migrations/..._content.sql).
const (
	RevisionBuild    = "revision.build"
	QBBuild          = "qb.build"
	RunPurge         = "run.purge"
	RunRebuildPublic = "run.rebuild_public"
	RepoCreate       = "repo.create"
	RepoSyncAccess   = "repo.sync_access"
	RunStatusMove    = "run.status_move"
	CertificateIssue = "certificate.issue"
	UserErasure      = "user.erasure"
	IdentityLock     = "system.identity_lock"
	// Core's queue_rejection_note queues it, in pgdb's 20270102150000_rejection_note_job.
	RunRejectionNote = "run.rejection_note"
)

// New is what a caller gives to start a Job. Empty strings are null.
type New struct {
	Kind      string
	CreatedBy string
	RunID     string
	CourseID  string
	UploadID  string
	Params    map[string]any
}

// Ref is the job reference object, {id, href} (api.md section 1, References).
type Ref struct {
	ID   string `json:"id"`
	Href string `json:"href"`
}

// RefOf makes the reference for a Job id.
func RefOf(id string) *Ref { return &Ref{ID: id, Href: "/api/v1/jobs/" + id} }

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Insert writes a queued Job with q, which should be the transaction of the
// change that starts it, and returns its id. The worker looks for
// queued Jobs in the database, so nothing has to be sent.
func Insert(ctx context.Context, q db.Q, n New) (string, error) {
	params := n.Params
	if params == nil {
		params = map[string]any{}
	}
	b, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	var id string
	err = q.QueryRow(ctx, `
		INSERT INTO job (kind, created_by, run_id, course_id, upload_id, params)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		n.Kind, nullable(n.CreatedBy), nullable(n.RunID), nullable(n.CourseID), nullable(n.UploadID), b).Scan(&id)
	return id, err
}

// QueueCertificate queues certificate.issue for a completed enrolment when its
// Run has certificate_rules (api.md section 3, Job). The worker judges the
// rules; here any rules count, and a Run without them gives no certificate
// _(assumed)_. The system starts the Job, so created_by is null _(assumed)_.
// An enrolment gets one such Job unless it failed.
func QueueCertificate(ctx context.Context, q db.Q, enrolmentID string) error {
	_, err := q.Exec(ctx, `
		INSERT INTO job (kind, run_id, params)
		SELECT $1, e.run_id, jsonb_build_object('enrolment_id', e.id)
		  FROM enrolment e JOIN run ru ON ru.id = e.run_id
		 WHERE e.id = $2
		   AND jsonb_typeof(ru.certificate_rules) <> 'null'
		   AND NOT EXISTS (SELECT 1 FROM job j
		                    WHERE j.kind = $1 AND j.run_id = e.run_id
		                      AND j.status <> 'failed'
		                      AND j.params ->> 'enrolment_id' = e.id::text)`,
		CertificateIssue, enrolmentID)
	return err
}

// RunRef is the run reference inside a Job.
type RunRef struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Name  string `json:"name"`
}

// CourseRef is the course reference inside a Job.
type CourseRef struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Code  string `json:"code"`
	Title string `json:"title"`
}

// UserRef is {id}.
type UserRef struct {
	ID string `json:"id"`
}

// Job is the Job object of api.md section 3.
type Job struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Run        *RunRef         `json:"run"`
	Course     *CourseRef      `json:"course"`
	CreatedBy  *UserRef        `json:"created_by"`
	CreatedAt  ist.Time        `json:"created_at"`
	StartedAt  ist.Time        `json:"started_at"`
	FinishedAt ist.Time        `json:"finished_at"`
	UpdatedAt  ist.Time        `json:"updated_at"`
	Result     json.RawMessage `json:"result"`
	Problem    json.RawMessage `json:"problem"`
	Warnings   json.RawMessage `json:"warnings"`
}

// Get reads one Job with its references. pgx.ErrNoRows if there is none.
func Get(ctx context.Context, q db.Q, id string) (*Job, error) {
	var j Job
	var runID, runShort, runName, courseID, courseSlug, courseCode, courseTitle, createdBy *string
	var created, updated time.Time
	var started, finished *time.Time
	var result, problem, warnings []byte
	err := q.QueryRow(ctx, `
		SELECT j.id, j.kind, j.status,
		       ru.id::text, rc.code || '-' || ru.code, ru.name,
		       c.id::text, c.slug, c.code, c.title,
		       j.created_by::text, j.created_at, j.started_at, j.finished_at, j.updated_at,
		       j.result, j.problem, j.warnings
		  FROM job j
		  LEFT JOIN run ru ON ru.id = j.run_id
		  LEFT JOIN course rc ON rc.id = ru.course_id
		  LEFT JOIN course c ON c.id = j.course_id
		 WHERE j.id = $1`, id).Scan(
		&j.ID, &j.Kind, &j.Status, &runID, &runShort, &runName,
		&courseID, &courseSlug, &courseCode, &courseTitle,
		&createdBy, &created, &started, &finished, &updated, &result, &problem, &warnings)
	if err != nil {
		return nil, err
	}
	if runID != nil {
		j.Run = &RunRef{ID: *runID, Short: *runShort, Name: *runName}
	}
	if courseID != nil {
		j.Course = &CourseRef{ID: *courseID, Short: *courseSlug, Code: *courseCode, Title: *courseTitle}
	}
	if createdBy != nil {
		j.CreatedBy = &UserRef{ID: *createdBy}
	}
	j.CreatedAt, j.UpdatedAt = ist.Of(created), ist.Of(updated)
	j.StartedAt, j.FinishedAt = ist.OfPtr(started), ist.OfPtr(finished)
	j.Result, j.Problem, j.Warnings = orNull(result), orNull(problem), orNull(warnings)
	return &j, nil
}

func orNull(b []byte) json.RawMessage {
	if b == nil {
		return json.RawMessage("null")
	}
	return b
}

// NotFound reports a missing Job.
func NotFound(err error) bool { return db.NotFound(err) }
