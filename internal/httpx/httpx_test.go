package httpx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestTimeOutputIsAlwaysIST(t *testing.T) {
	var v Time
	if err := json.Unmarshal([]byte(`"2027-01-10T03:30:00Z"`), &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), `"2027-01-10T09:00:00+05:30"`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestTimeInputWithoutOffsetIsRejected(t *testing.T) {
	for _, in := range []string{`"2027-01-10T09:00:00"`, `"2027-01-10"`, `"tomorrow"`, `12`} {
		var v Time
		if err := json.Unmarshal([]byte(in), &v); err == nil {
			t.Errorf("%s: expected an error", in)
		}
	}
}

func TestTimePtrNilPrintsNull(t *testing.T) {
	out, _ := json.Marshal(struct {
		At *Time `json:"at"`
	}{TimePtr(nil)})
	if string(out) != `{"at":null}` {
		t.Fatalf("got %s", out)
	}
}

func TestCursorRoundTripAndRules(t *testing.T) {
	c := NewCursorCodec([]byte("secret"))
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, IST)
	c.now = func() time.Time { return now }

	bind := Binding("filter=a", "sort=-created_at", "user=u1")
	tok, err := c.Encode(map[string]string{"id": "x9"}, bind)
	if err != nil {
		t.Fatal(err)
	}

	var pos map[string]string
	if err := c.Decode(tok, bind, &pos); err != nil || pos["id"] != "x9" {
		t.Fatalf("round trip failed: %v %v", err, pos)
	}

	// Another filter, sort or caller is refused.
	if err := c.Decode(tok, Binding("filter=b", "sort=-created_at", "user=u1"), &pos); !errors.Is(err, ErrBadCursor) {
		t.Errorf("other binding: got %v", err)
	}
	// A cursor from another secret is refused.
	other := NewCursorCodec([]byte("other"))
	other.now = c.now
	if err := other.Decode(tok, bind, &pos); !errors.Is(err, ErrBadCursor) {
		t.Errorf("other secret: got %v", err)
	}
	// A tampered cursor is refused.
	if err := c.Decode("A"+tok, bind, &pos); !errors.Is(err, ErrBadCursor) {
		t.Errorf("tampered: got %v", err)
	}
	// An expired cursor is refused.
	c.now = func() time.Time { return now.Add(CursorTTL + time.Second) }
	if err := c.Decode(tok, bind, &pos); !errors.Is(err, ErrBadCursor) {
		t.Errorf("expired: got %v", err)
	}
}

func TestParseLimit(t *testing.T) {
	cases := []struct {
		query   string
		max     int
		want    int
		wantErr bool
	}{
		{"", 100, 20, false},
		{"limit=50", 100, 50, false},
		{"limit=100", 100, 100, false},
		{"limit=101", 100, 0, true},
		{"limit=0", 100, 0, true},
		{"limit=abc", 100, 0, true},
		{"limit=60", 50, 0, true},    // the setting lowers the maximum
		{"", 10, 10, false},          // the default never exceeds the maximum
		{"limit=300", 1000, 0, true}, // the setting cannot raise the hard ceiling
	}
	for _, c := range cases {
		q, _ := url.ParseQuery(c.query)
		got, err := ParseLimit(q, c.max)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("%q max %d: got %d, %v", c.query, c.max, got, err)
		}
		var le *LimitError
		if err != nil && (!errors.As(err, &le) || le.Max <= 0) {
			t.Errorf("%q: error should be a *LimitError carrying the maximum", c.query)
		}
	}
}

func TestRequireIfMatch(t *testing.T) {
	etag := StrongETag([]byte("body"))
	cases := []struct {
		header string
		ok     bool
		status int
	}{
		{"", false, 428},
		{`"stale"`, false, 412},
		{etag, true, 200},
		{`"a", ` + etag, true, 200},
		{"*", true, 200},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPatch, "/x", nil)
		if c.header != "" {
			r.Header.Set("If-Match", c.header)
		}
		w := httptest.NewRecorder()
		ok := RequireIfMatch(w, r, etag)
		if ok != c.ok {
			t.Errorf("If-Match %q: ok = %v", c.header, ok)
		}
		if !c.ok && w.Code != c.status {
			t.Errorf("If-Match %q: status %d, want %d", c.header, w.Code, c.status)
		}
	}
}

func TestRequestIDKeptOrReplaced(t *testing.T) {
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Request-Id", "edge-req_12345")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("X-Request-Id"); got != "edge-req_12345" {
		t.Errorf("valid id should be kept, got %q", got)
	}

	for _, bad := range []string{"short", "has space in it!", strings.Repeat("a", 65)} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Request-Id", bad)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		got := w.Header().Get("X-Request-Id")
		if got == bad || !requestIDPattern.MatchString(got) {
			t.Errorf("%q should be replaced by a valid id, got %q", bad, got)
		}
	}
}

func TestProblemShape(t *testing.T) {
	var got map[string]any
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteProblem(w, r, ItemIDsInUse, "3 item ids are referenced.", map[string]any{
			"item_ids": []string{"a3f-0b2-04"},
			"status":   999, // an extra member must not overwrite a standard one
		})
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/runs/a3f-0b2/revisions", nil))

	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("content type %q", ct)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != ProblemBase+"item-ids-in-use" || got["status"] != float64(409) {
		t.Errorf("unexpected problem: %v", got)
	}
	if got["request_id"] != w.Header().Get("X-Request-Id") {
		t.Errorf("request_id %v does not match the header", got["request_id"])
	}
	if got["instance"] != "/api/v1/runs/a3f-0b2/revisions" || got["item_ids"] == nil {
		t.Errorf("missing members: %v", got)
	}
}

func TestUnauthorizedProblemHasWWWAuthenticate(t *testing.T) {
	w := httptest.NewRecorder()
	WriteProblem(w, httptest.NewRequest(http.MethodGet, "/", nil), Unauthenticated, "", nil)
	if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q", got)
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.9:5555"
	if got := ClientIP(r, ""); got != "10.0.0.9" {
		t.Errorf("no header: %q", got)
	}
	r.Header.Set("CF-Connecting-IP", "203.0.113.7, 10.0.0.1")
	if got := ClientIP(r, "CF-Connecting-IP"); got != "203.0.113.7" {
		t.Errorf("with header: %q", got)
	}
}
