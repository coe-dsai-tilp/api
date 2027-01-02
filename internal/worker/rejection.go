package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// RejectionNote does the run.rejection_note Jobs: the forum makes a staff_note from the
// User who rejected a Run to its authors (api.md section 3, Rejection).
type RejectionNote struct {
	URL   string // of the forum. Without it there is no forum, and no note
	Token string // the forum's callback token
}

// forumLimit is for one call. The forum asks Core twice before it answers.
const forumLimit = 30 * time.Second

// A redirect is not followed: it would send the token elsewhere, or turn the POST into a GET.
var forumClient = &http.Client{
	Timeout:       forumLimit,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Do is the Handler. The forum makes one thread for an Idempotency-Key, and answers a
// repeat with the same one, but only if the body is the same too. So the key is the id of
// the Job, and the body comes from nothing but its params, which do not change.
func (n RejectionNote) Do(ctx context.Context, job Job) (Save, error) {
	if n.URL == "" {
		return saveResult(nil, "There is no forum, so no note was made."), nil
	}
	var p struct {
		RunShort string   `json:"run_short"`
		RunName  string   `json:"run_name"`
		Reason   string   `json:"reason"`
		Audience []string `json:"audience"`
	}
	if err := json.Unmarshal(job.Params, &p); err != nil || job.RunID == nil || job.CreatedBy == nil {
		return nil, web.Problem(web.Validation, "The Job does not say what the note is about.")
	}
	body, err := json.Marshal(map[string]any{
		"run": *job.RunID, "author": *job.CreatedBy, "audience": p.Audience,
		"title": "Run rejected: " + p.RunShort,
		"body":  "Run " + p.RunShort + " (" + p.RunName + ") was sent back to draft.\n\nReason: " + p.Reason,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL+"/forum/api/v1/internal/notes", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+n.Token)
	req.Header.Set("Idempotency-Key", job.ID)
	res, err := forumClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, web.MaxBodyBytes))
	if err != nil {
		return nil, err
	}
	var said struct {
		Ref  string `json:"ref"`
		Type string `json:"type"` // of a problem. A thread has one too
	}
	_ = json.Unmarshal(answer, &said)
	problem := path.Base(said.Type)

	switch s := res.StatusCode; {
	case s == http.StatusCreated || s == http.StatusOK:
		if said.Ref == "" {
			return nil, errors.New("the forum did not say which thread it made")
		}
		return saveResult(map[string]any{"thread": said.Ref}), nil
	case s >= 500, s == http.StatusRequestTimeout, s == http.StatusTooEarly, s == http.StatusTooManyRequests,
		// The callback token is wrong here or there. That is put right without touching the Job.
		s == http.StatusUnauthorized,
		// An earlier try is still at it, or was cut off.
		s == http.StatusConflict && problem == web.IdempotencyInProgress.Suffix:
		return nil, fmt.Errorf("the forum answered %d %s", s, problem)
	default:
		// People read this, and it stays in the audit log. What the forum wrote is not checked for that.
		return nil, web.Problem(web.Validation, fmt.Sprintf("The forum refused the note about the rejected Run, with status %d.", s))
	}
}

func saveResult(result any, warnings ...any) Save {
	return func(context.Context, pgx.Tx) (any, []any, error) { return result, warnings, nil }
}
