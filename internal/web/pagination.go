package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Paging rules (api.md section 1, Pagination):
//   - limit defaults to 20 _(assumed)_; its maximum is the page_size_max
//     setting, which can only lower the hard ceiling of 100.
//   - cursors are opaque, signed, expire after 24 hours _(assumed)_, and are
//     bound to their endpoint, filter and sort, and, for lists that are not
//     public, to the caller.
const (
	DefaultLimit = 20
	HardCeiling  = 100
	CursorTTL    = 24 * time.Hour
)

// Pager signs and checks cursors.
type Pager struct {
	Secret []byte
	now    func() time.Time
}

// NewPager makes a Pager with the signing secret.
func NewPager(secret []byte) *Pager { return &Pager{Secret: secret, now: time.Now} }

// Page is a parsed page request.
type Page struct {
	Limit int
	// After is the sort key of the last row of the previous page, or nil for
	// the first page. Its meaning is up to the endpoint.
	After []string
	bind  string
}

type cursorBody struct {
	K []string `json:"k"`
	B string   `json:"b"`
	E int64    `json:"e"`
}

func bindHash(bind string) string {
	h := sha256.Sum256([]byte(bind))
	return hex.EncodeToString(h[:8])
}

// Parse reads limit and cursor from the query. bind names everything the
// cursor must stay tied to: the endpoint, the filter and sort, and the caller
// for lists that are not public. maxLimit is the page_size_max setting.
func (p *Pager) Parse(r *http.Request, bind string, maxLimit int) (Page, error) {
	if maxLimit <= 0 || maxLimit > HardCeiling {
		maxLimit = HardCeiling
	}
	pg := Page{Limit: min(DefaultLimit, maxLimit), bind: bind}
	q := r.URL.Query()

	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return pg, InvalidField("?limit", "limit must be a whole number of 1 or more.")
		}
		if n > maxLimit {
			// api.md: the problem body carries the current maximum. The member
			// name is not fixed by the docs _(assumed)_.
			return pg, InvalidField("?limit", "limit must be at most %d.", maxLimit).With("max_limit", maxLimit)
		}
		pg.Limit = n
	}

	if c := q.Get("cursor"); c != "" {
		k, err := p.decode(c, bind)
		if err != nil {
			return pg, err
		}
		pg.After = k
	}
	return pg, nil
}

// ParseBody is Parse for a search body, where limit and cursor are members
// of the JSON body rather than query parameters (api.md section 1, Search).
func (p *Pager) ParseBody(limit *int, cursor *string, bind string, maxLimit int) (Page, error) {
	if maxLimit <= 0 || maxLimit > HardCeiling {
		maxLimit = HardCeiling
	}
	pg := Page{Limit: min(DefaultLimit, maxLimit), bind: bind}
	if limit != nil {
		if *limit < 1 {
			return pg, InvalidField("/limit", "limit must be a whole number of 1 or more.")
		}
		if *limit > maxLimit {
			return pg, InvalidField("/limit", "limit must be at most %d.", maxLimit).With("max_limit", maxLimit)
		}
		pg.Limit = *limit
	}
	if cursor != nil && *cursor != "" {
		k, err := p.decode(*cursor, bind)
		if err != nil {
			if e, ok := err.(*Error); ok {
				if errs, ok := e.Extra["errors"].([]FieldError); ok && len(errs) == 1 {
					errs[0].Pointer = "/cursor"
				}
			}
			return pg, err
		}
		pg.After = k
	}
	return pg, nil
}

func (p *Pager) sign(payload []byte) []byte {
	m := hmac.New(sha256.New, p.Secret)
	m.Write(payload)
	return m.Sum(nil)
}

func (p *Pager) decode(c, bind string) ([]string, error) {
	bad := InvalidField("?cursor", "The cursor is not valid for this list. Start again from the first page.")
	parts := strings.Split(c, ".")
	if len(parts) != 2 {
		return nil, bad
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	sig, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil || !hmac.Equal(sig, p.sign(payload)) {
		return nil, bad
	}
	var body cursorBody
	if json.Unmarshal(payload, &body) != nil {
		return nil, bad
	}
	if body.B != bindHash(bind) {
		return nil, bad
	}
	if p.now().Unix() > body.E {
		return nil, InvalidField("?cursor", "The cursor has expired. Start again from the first page.")
	}
	return body.K, nil
}

// Cursor makes the cursor that follows a row with the sort key k.
func (p *Pager) Cursor(pg Page, k []string) string {
	payload, _ := json.Marshal(cursorBody{K: k, B: bindHash(pg.bind), E: p.now().Add(CursorTTL).Unix()})
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(p.sign(payload))
}

// List is the shape of every paged response.
type List[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// Finish trims a result fetched with Limit+1 rows and sets next_cursor from
// the sort key of the last row kept.
func Finish[T any](p *Pager, pg Page, rows []T, key func(T) []string) List[T] {
	out := List[T]{Items: rows}
	if out.Items == nil {
		out.Items = []T{}
	}
	if len(rows) > pg.Limit {
		out.Items = rows[:pg.Limit]
		c := p.Cursor(pg, key(out.Items[pg.Limit-1]))
		out.NextCursor = &c
	}
	return out
}
