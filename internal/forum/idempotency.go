package forum

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coe-dsai-tilp/api/internal/web"
)

const (
	// IdempotencyHeader matches Core's retry header name.
	IdempotencyHeader  = "Idempotency-Key"
	idempotencyTTL     = 24 * time.Hour
	maxIdemEntries     = 10000
	defaultIdemLimit   = time.Minute
	idemFinishLimit    = 30 * time.Second
)

var replayHeaders = []string{"Content-Type", "Location", "ETag", "Retry-After", "Cache-Control"}

type savedFlagKey struct{}

func trackSaved(ctx context.Context) context.Context {
	return context.WithValue(ctx, savedFlagKey{}, &atomic.Bool{})
}

func markSaved(ctx context.Context) {
	if flag, ok := ctx.Value(savedFlagKey{}).(*atomic.Bool); ok && flag != nil {
		flag.Store(true)
	}
}

func wasSaved(ctx context.Context) bool {
	if flag, ok := ctx.Value(savedFlagKey{}).(*atomic.Bool); ok && flag != nil {
		return flag.Load()
	}
	return false
}

// SavedResponse holds a completed response for Idempotency-Key replay.
type SavedResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

// IdempotencyStore stores caller-scoped idempotency records for 24 hours.
type IdempotencyStore interface {
	Claim(ctx context.Context, scopeKey, requestHash string) (claimed bool, existing *SavedResponse, mismatch bool, inProgress bool, err error)
	Save(ctx context.Context, scopeKey string, resp SavedResponse) error
	Release(ctx context.Context, scopeKey string) error
}

type memIdemEntry struct {
	hash      string
	expiresAt time.Time
	done      bool
	resp      SavedResponse
}

// MemoryIdempotencyStore is a bounded, process-local IdempotencyStore.
type MemoryIdempotencyStore struct {
	mu      sync.Mutex
	entries map[string]memIdemEntry
	now     func() time.Time
}

func NewMemoryIdempotencyStore() *MemoryIdempotencyStore {
	return &MemoryIdempotencyStore{
		entries: map[string]memIdemEntry{},
		now:     time.Now,
	}
}

func (m *MemoryIdempotencyStore) sweepLocked(now time.Time) {
	for k, e := range m.entries {
		if now.After(e.expiresAt) {
			delete(m.entries, k)
		}
	}
}

func (m *MemoryIdempotencyStore) Claim(_ context.Context, scopeKey, requestHash string) (bool, *SavedResponse, bool, bool, error) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) >= maxIdemEntries {
		m.sweepLocked(now)
	}
	if e, ok := m.entries[scopeKey]; ok && now.Before(e.expiresAt) {
		if e.hash != requestHash {
			return false, nil, true, false, nil
		}
		if !e.done {
			return false, nil, false, true, nil
		}
		cp := SavedResponse{
			Status:  e.resp.Status,
			Headers: e.resp.Headers.Clone(),
			Body:    append([]byte(nil), e.resp.Body...),
		}
		return false, &cp, false, false, nil
	}
	m.entries[scopeKey] = memIdemEntry{
		hash:      requestHash,
		expiresAt: now.Add(idempotencyTTL),
	}
	return true, nil, false, false, nil
}

func (m *MemoryIdempotencyStore) Save(_ context.Context, scopeKey string, resp SavedResponse) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[scopeKey]
	if !ok {
		return nil
	}
	e.done = true
	e.resp = SavedResponse{
		Status:  resp.Status,
		Headers: resp.Headers.Clone(),
		Body:    append([]byte(nil), resp.Body...),
	}
	m.entries[scopeKey] = e
	return nil
}

func (m *MemoryIdempotencyStore) Release(_ context.Context, scopeKey string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, scopeKey)
	return nil
}

type respRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *respRecorder) Header() http.Header         { return r.header }
func (r *respRecorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *respRecorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
}

func hashRequest(r *http.Request, body []byte) string {
	h := sha256.New()
	h.Write([]byte(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func idemFinishCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), idemFinishLimit)
}

// withIdempotency wraps a POST handler with caller-scoped Idempotency-Key rules
// matching Core's contract:
//   - Same key + same request: replay stored response (including 4xx).
//   - Same key + different request: 422 idempotency-key-reuse.
//   - Same key while in flight: 409 idempotency-in-progress.
//   - 5xx or unexpected error: release key unless work may have already committed.
//   - Client disconnects do not cancel the in-flight call once claimed.
func (s *Server) withIdempotency(callerScope string, w http.ResponseWriter, r *http.Request, next func(http.ResponseWriter, *http.Request) error) error {
	key := strings.TrimSpace(r.Header.Get(IdempotencyHeader))
	if key == "" || r.Method != http.MethodPost {
		return next(w, r)
	}
	if !isUUID(key) {
		return web.Problem(web.MalformedRequest, "Idempotency-Key must be a UUID.")
	}
	store := s.Idempotency
	if store == nil {
		return next(w, r)
	}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, web.MaxBodyBytes))
	if err != nil {
		return web.Problem(web.MalformedRequest, "The body could not be read.")
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	scopeKey := callerScope + ":" + strings.ToLower(key)
	hash := hashRequest(r, raw)

	// Detach from client cancellation once claimed so keys don't remain stuck in-progress.
	ctx, cancel := context.WithTimeout(trackSaved(context.WithoutCancel(r.Context())), defaultIdemLimit)
	defer cancel()
	r = r.WithContext(ctx)

	claimed, existing, mismatch, inProgress, err := store.Claim(ctx, scopeKey, hash)
	if err != nil {
		return err
	}
	if !claimed {
		if mismatch {
			return web.Problem(web.IdempotencyKeyReuse, "This Idempotency-Key was used with a different request.")
		}
		if inProgress {
			return web.Problem(web.IdempotencyInProgress, "A request with this Idempotency-Key is still running.").
				Header("Retry-After", "1")
		}
		if existing == nil {
			return web.Problem(web.IdempotencyInProgress, "Retry the request.")
		}
		writeSavedResponse(w, *existing)
		return nil
	}

	releaseOrKeep := func() {
		if wasSaved(ctx) || ctx.Err() != nil {
			s.logger().WarnContext(ctx, "idempotency: failed call may have saved its work, key kept", "request_id", web.RequestID(ctx))
			return
		}
		fctx, fcancel := idemFinishCtx(ctx)
		defer fcancel()
		if err := store.Release(fctx, scopeKey); err != nil {
			s.logger().ErrorContext(fctx, "idempotency: key not released", "err", err, "request_id", web.RequestID(ctx))
		}
	}

	rec := &respRecorder{header: http.Header{}}
	herr := next(rec, r)
	if herr != nil {
		var p *web.Error
		if !errors.As(herr, &p) {
			releaseOrKeep()
			return herr
		}
		rec = &respRecorder{header: http.Header{}}
		web.WriteProblem(rec, r, p)
	}
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	if rec.status >= 500 {
		releaseOrKeep()
	} else {
		kept := http.Header{}
		for _, k := range replayHeaders {
			if v := rec.header.Get(k); v != "" {
				kept.Set(k, v)
			}
		}
		if len(bytes.TrimSpace(rec.body.Bytes())) == 0 || json.Valid(rec.body.Bytes()) {
			fctx, fcancel := idemFinishCtx(ctx)
			defer fcancel()
			if err := store.Save(fctx, scopeKey, SavedResponse{
				Status:  rec.status,
				Headers: kept,
				Body:    rec.body.Bytes(),
			}); err != nil {
				s.logger().ErrorContext(fctx, "idempotency: response not stored", "err", err, "request_id", web.RequestID(ctx))
			}
		}
	}
	writeSavedResponse(w, SavedResponse{Status: rec.status, Headers: rec.header, Body: rec.body.Bytes()})
	return nil
}

func writeSavedResponse(w http.ResponseWriter, resp SavedResponse) {
	for k, vs := range resp.Headers {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.Status)
	_, _ = w.Write(resp.Body)
}
