package web

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyClientIP
)

// Chain applies middleware so that the first one listed runs first.
func Chain(h http.Handler, mw ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// A request id sent by the client or the edge is kept if it is 8 to 64
// characters of [A-Za-z0-9_-]; otherwise the server makes its own
// (api.md section 1, Audit and request ids).
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])
}

// RequestIDMiddleware keeps or makes the request id and returns it on
// X-Request-Id.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !requestIDPattern.MatchString(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyRequestID, id)))
	})
}

// RequestID returns the id of the current request.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(keyRequestID).(string)
	return id
}

// ClientIPMiddleware reads the real client IP. Behind the edge it comes from
// a configured header (architecture decision 8, for example
// CF-Connecting-IP). Clients cannot set it, because the edge overwrites the
// header. With no header configured, the TCP peer address is used.
func ClientIPMiddleware(header string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := ""
			if header != "" {
				ip = strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0])
			}
			if net.ParseIP(ip) == nil {
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					host = r.RemoteAddr
				}
				ip = host
			}
			if net.ParseIP(ip) == nil {
				ip = ""
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyClientIP, ip)))
		})
	}
}

// ClientIP returns the client IP, or "" if unknown.
func ClientIP(ctx context.Context) string {
	ip, _ := ctx.Value(keyClientIP).(string)
	return ip
}

// SecurityHeaders adds browser hardening headers and handles CORS for the
// explicitly configured browser origins. An empty allow-list disables CORS.
func SecurityHeaders(origins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		allowed[strings.TrimRight(strings.TrimSpace(origin), "/")] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")

			origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
			// Always, so a cache never serves an answer made for another origin.
			if len(allowed) > 0 {
				h.Add("Vary", "Origin")
			}
			if origin != "" {
				if _, ok := allowed[origin]; ok {
					h.Set("Access-Control-Allow-Origin", origin)
					h.Set("Access-Control-Expose-Headers", "ETag, Location, Retry-After, X-Request-Id")
				}
			}
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				if _, ok := allowed[origin]; !ok {
					WriteProblem(w, r, Problem(Forbidden, "The origin is not allowed."))
					return
				}
				h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, Idempotency-Key, Content-Digest, Accept")
				h.Set("Access-Control-Max-Age", "600")
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type rateWindow struct {
	start time.Time
	count int
}

// limiter counts calls per key in one-minute windows, in this process only.
type limiter struct {
	perMinute int
	mu        sync.Mutex
	windows   map[string]rateWindow
	swept     time.Time
}

func newLimiter(perMinute int) *limiter {
	return &limiter{perMinute: perMinute, windows: map[string]rateWindow{}}
}

// allow counts a call of key. Over the limit, it sets Retry-After on w and
// returns false.
func (l *limiter) allow(w http.ResponseWriter, key string) bool {
	now := time.Now()
	l.mu.Lock()
	window := l.windows[key]
	if window.start.IsZero() || now.Sub(window.start) >= time.Minute {
		window = rateWindow{start: now}
	}
	window.count++
	l.windows[key] = window
	// At most once a minute, so a busy minute does not walk the map
	// on every request.
	if len(l.windows) > 10000 && now.Sub(l.swept) >= time.Minute {
		l.swept = now
		for k, value := range l.windows {
			if now.Sub(value.start) >= time.Minute {
				delete(l.windows, k)
			}
		}
	}
	limited := window.count > l.perMinute
	retryAfter := int(time.Until(window.start.Add(time.Minute)).Seconds()) + 1
	l.mu.Unlock()
	if limited {
		w.Header().Set("Retry-After", strconv.Itoa(max(retryAfter, 1)))
	}
	return !limited
}

func rateLimited() *Error { return Problem(RateLimited, "Try again after the indicated delay.") }

// CourseSearchRateLimit is a process-local fallback for deployments where the
// edge rate limit is absent. A non-positive limit disables it.
func CourseSearchRateLimit(perMinute int) func(http.Handler) http.Handler {
	l := newLimiter(perMinute)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if perMinute <= 0 || r.Method != http.MethodPost || r.URL.Path != "/api/v1/courses/search" {
				next.ServeHTTP(w, r)
				return
			}
			key := ClientIP(r.Context())
			if key == "" {
				key = r.RemoteAddr
			}
			if !l.allow(w, key) {
				WriteProblem(w, r, rateLimited())
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitBy is the same fallback for one route, counted per key(r). It goes
// inside the guard when the key is the caller. A non-positive limit disables it.
func RateLimitBy(perMinute int, key func(*http.Request) string, next HandlerFunc) HandlerFunc {
	l := newLimiter(perMinute)
	return func(w http.ResponseWriter, r *http.Request) error {
		if perMinute > 0 && !l.allow(w, key(r)) {
			return rateLimited()
		}
		return next(w, r)
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// AccessLog writes one line per request. It logs no bodies, tokens or
// personal data.
func AccessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)
			log.InfoContext(r.Context(), "http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"bytes", rec.bytes,
				"ms", time.Since(start).Milliseconds(),
				"request_id", RequestID(r.Context()),
			)
		})
	}
}

// CheckURL refuses text in the path or the query that PostgreSQL cannot take:
// a zero character, or bytes that are not UTF-8. No path has it, so there it is
// a 404.
func CheckURL(next http.Handler) http.Handler {
	bad := func(s string) bool { return strings.Contains(s, "\x00") || !utf8.ValidString(s) }
	return HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		if bad(r.URL.Path) {
			return Problem(NotFound, "No such endpoint.")
		}
		for k, vs := range r.URL.Query() {
			if bad(k) {
				return InvalidField("", "A query parameter has a name that is not valid text.")
			}
			for _, v := range vs {
				if bad(v) {
					return InvalidField("?"+k, "Must be valid UTF-8 text without the zero character (U+0000).")
				}
			}
		}
		next.ServeHTTP(w, r)
		return nil
	})
}

// Recover turns a panic into 500 internal and logs the stack.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if v := recover(); v != nil {
					if v == http.ErrAbortHandler {
						panic(v)
					}
					log.ErrorContext(r.Context(), "panic",
						"request_id", RequestID(r.Context()), "panic", v, "stack", string(debug.Stack()))
					WriteProblem(w, r, Problem(Internal, ""))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
