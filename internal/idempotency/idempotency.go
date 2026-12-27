// Package idempotency honours the optional Idempotency-Key header on POST
// calls that create, start a Job or act (commons docs/api.md section 1,
// Retries), using Core's idempotency_key table.
//
//   - Keys are client-made UUIDs, scoped to the caller _(assumed)_.
//   - The key and the response are kept for 24 hours _(assumed)_; the
//     table's default expiry does that.
//   - Same key and same request: the stored response is replayed.
//   - Same key, different request: 422 idempotency-key-reuse.
//   - Same key while the first request still runs: 409 idempotency-in-progress.
//
// Responses with a status of 500 or more are not stored, so a retry runs
// the call again. But a call that failed after it saved its work, or that may
// have saved it, keeps its key in progress until it expires: a retry gets a 409,
// and nothing is done twice.
//
// A call with a key goes on when its client is gone, because the client will
// retry. The retry then gets the response, and nothing is done twice.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Header is the request header name.
const Header = "Idempotency-Key"

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// replayHeaders are the response headers kept with a stored response.
var replayHeaders = []string{"Content-Type", "Location", "ETag", "Retry-After", "Cache-Control"}

// defaultLimit is as long as the server's WriteTimeout _(assumed)_: after that
// no client gets the response.
const defaultLimit = time.Minute

// finishLimit is how long storing the response or releasing the key may take.
// It is long, because a key that is not released blocks retries for 24 hours.
const finishLimit = 30 * time.Second

// Store wraps handlers with the key rules.
type Store struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// Limit is how long a call with a key may take. Zero means one minute.
	Limit time.Duration
}

// recorder captures a response so that it can be stored and then sent.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
}

func requestHash(r *http.Request, body []byte) string {
	h := sha256.New()
	h.Write([]byte(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Wrap applies the rules to next. A call without the header, or by an
// anonymous caller, runs as it is.
func (s *Store) Wrap(next web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		key := strings.TrimSpace(r.Header.Get(Header))
		caller := auth.Caller(r.Context())
		if key == "" || caller == nil || r.Method != http.MethodPost {
			return next(w, r)
		}
		if !uuidPattern.MatchString(key) {
			return web.Problem(web.MalformedRequest, "Idempotency-Key must be a UUID.")
		}
		key = strings.ToLower(key)

		body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, web.MaxBodyBytes))
		if err != nil {
			return web.Problem(web.MalformedRequest, "The body could not be read.")
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		hash := requestHash(r, body)

		// From here on the call does not end with the connection. Else the key
		// would stay in progress for 24 hours.
		limit := s.Limit
		if limit == 0 {
			limit = defaultLimit
		}
		ctx, cancel := context.WithTimeout(db.TrackSaved(context.WithoutCancel(r.Context())), limit)
		defer cancel()
		r = r.WithContext(ctx)
		claimed, err := s.claim(ctx, caller.User.ID, key, hash)
		if err != nil {
			return err
		}
		if !claimed {
			return s.replay(ctx, w, caller.User.ID, key, hash)
		}

		rec := &recorder{header: http.Header{}}
		herr := next(rec, r)
		if herr != nil {
			var p *web.Error
			if !errors.As(herr, &p) {
				s.failed(ctx, caller.User.ID, key)
				return herr
			}
			rec = &recorder{header: http.Header{}}
			web.WriteProblem(rec, r, p)
		}
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		if rec.status >= 500 {
			s.failed(ctx, caller.User.ID, key)
		} else if err := s.save(ctx, caller.User.ID, key, rec); err != nil {
			s.Log.ErrorContext(ctx, "idempotency: response not stored", "err", err, "request_id", web.RequestID(ctx))
		}
		send(w, rec.header, rec.status, rec.body.Bytes())
		return nil
	}
}

// claim inserts the key, or reports that it is already there. An expired
// row is cleared first, so its key can be used again.
func (s *Store) claim(ctx context.Context, userID, key, hash string) (bool, error) {
	if _, err := s.Pool.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id = $1 AND key = $2 AND expires_at < now()`, userID, key); err != nil {
		return false, err
	}
	tag, err := s.Pool.Exec(ctx, `
		INSERT INTO idempotency_key (user_id, key, request_sha256) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, key) DO NOTHING`, userID, key, hash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) replay(ctx context.Context, w http.ResponseWriter, userID, key, hash string) error {
	var stored string
	var status *int
	var headers, body []byte
	err := s.Pool.QueryRow(ctx, `
		SELECT request_sha256, response_status, response_headers, response_body
		  FROM idempotency_key WHERE user_id = $1 AND key = $2`, userID, key).Scan(&stored, &status, &headers, &body)
	if db.NotFound(err) {
		// Released between the claim and now: the first call failed.
		return web.Problem(web.IdempotencyInProgress, "Retry the request.")
	}
	if err != nil {
		return err
	}
	if stored != hash {
		return web.Problem(web.IdempotencyKeyReuse, "This Idempotency-Key was used with a different request.")
	}
	if status == nil {
		return web.Problem(web.IdempotencyInProgress, "The first request with this Idempotency-Key is still running.").
			Header("Retry-After", "1")
	}
	h := http.Header{}
	var m map[string]string
	if json.Unmarshal(headers, &m) == nil {
		for k, v := range m {
			h.Set(k, v)
		}
	}
	var out []byte
	if body != nil && string(body) != "null" {
		out = append(body, '\n')
	}
	send(w, h, *status, out)
	return nil
}

// finishing is the context for what comes after the call, which must also work
// when the call used up its time.
func finishing(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finishLimit)
}

func (s *Store) save(ctx context.Context, userID, key string, rec *recorder) error {
	ctx, cancel := finishing(ctx)
	defer cancel()
	h := map[string]string{}
	for _, k := range replayHeaders {
		if v := rec.header.Get(k); v != "" {
			h[k] = v
		}
	}
	hb, _ := json.Marshal(h)
	var body any
	if b := bytes.TrimSpace(rec.body.Bytes()); len(b) > 0 {
		if !json.Valid(b) {
			return errors.New("response body is not JSON")
		}
		body = json.RawMessage(b)
	}
	_, err := s.Pool.Exec(ctx, `
		UPDATE idempotency_key SET response_status = $3, response_headers = $4, response_body = $5
		 WHERE user_id = $1 AND key = $2`, userID, key, rec.status, hb, body)
	return err
}

// failed releases the key of a call that failed, so that a retry runs it again.
// Not when its work is saved, or may be.
func (s *Store) failed(ctx context.Context, userID, key string) {
	if db.Saved(ctx) || ctx.Err() != nil {
		s.Log.WarnContext(ctx, "idempotency: failed call may have saved its work, key kept", "request_id", web.RequestID(ctx))
		return
	}
	s.release(ctx, userID, key)
}

func (s *Store) release(ctx context.Context, userID, key string) {
	ctx, cancel := finishing(ctx)
	defer cancel()
	if _, err := s.Pool.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id = $1 AND key = $2`, userID, key); err != nil {
		s.Log.ErrorContext(ctx, "idempotency: key not released", "err", err)
	}
}

func send(w http.ResponseWriter, h http.Header, status int, body []byte) {
	for k, vs := range h {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
