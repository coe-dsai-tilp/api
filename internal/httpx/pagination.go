package httpx

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Defaults from api.md section 1, Pagination. Most are marked _(assumed)_
// there: the default limit, the hard ceiling and the cursor lifetime.
const (
	DefaultLimit = 20
	HardMaxLimit = 100
	CursorTTL    = 24 * time.Hour
)

// Page is the list shape: {"items": [...], "next_cursor": "..."|null}.
// The API gives no total count (decided in review).
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
	Truncated  bool    `json:"truncated,omitempty"`
}

// ErrBadCursor covers every reason a cursor is refused: bad signature, expired,
// or used with another filter, sort or caller. The caller answers 422 validation.
var ErrBadCursor = errors.New("invalid cursor")

// CursorCodec makes opaque, signed cursors that expire.
type CursorCodec struct {
	secret []byte
	now    func() time.Time
}

// NewCursorCodec signs cursors with an HMAC-SHA256 over the secret.
func NewCursorCodec(secret []byte) *CursorCodec {
	return &CursorCodec{secret: secret, now: time.Now}
}

type cursorBody struct {
	Position json.RawMessage `json:"k"`
	Binding  string          `json:"b"`
	Expires  int64           `json:"x"`
}

// Binding ties a cursor to the filter, the sort and, for lists that are not
// public, the caller. Pass every part that must match on the next call.
func Binding(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Encode makes a cursor for the position (any JSON value, for example the
// last row's sort key and id).
func (c *CursorCodec) Encode(position any, binding string) (string, error) {
	k, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(cursorBody{
		Position: k,
		Binding:  binding,
		Expires:  c.now().Add(CursorTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + c.sign(payload), nil
}

// Decode checks the signature, the lifetime and the binding, then fills position.
func (c *CursorCodec) Decode(token, binding string, position any) error {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(c.sign(payload))) {
		return ErrBadCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return ErrBadCursor
	}
	var body cursorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return ErrBadCursor
	}
	if c.now().Unix() > body.Expires || body.Binding != binding {
		return ErrBadCursor
	}
	if err := json.Unmarshal(body.Position, position); err != nil {
		return ErrBadCursor
	}
	return nil
}

func (c *CursorCodec) sign(payload string) string {
	m := hmac.New(sha256.New, c.secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// LimitError is a limit the caller may not use. Max is the current maximum,
// which the problem body carries.
type LimitError struct {
	Max    int
	Reason string
}

func (e *LimitError) Error() string { return e.Reason }

// ParseLimit reads ?limit=. The maximum is the platform setting page_size_max,
// which can only lower the hard ceiling of 100 fixed in code.
func ParseLimit(q url.Values, max int) (int, error) {
	if max <= 0 || max > HardMaxLimit {
		max = HardMaxLimit
	}
	s := q.Get("limit")
	if s == "" {
		return min(DefaultLimit, max), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, &LimitError{Max: max, Reason: "limit must be a positive integer"}
	}
	if n > max {
		return 0, &LimitError{Max: max, Reason: fmt.Sprintf("limit must be at most %d", max)}
	}
	return n, nil
}
