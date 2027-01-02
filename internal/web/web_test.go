package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	Chain(h, RequestIDMiddleware, ClientIPMiddleware("CF-Connecting-IP")).ServeHTTP(rec, req)
	return rec
}

func TestProblemShape(t *testing.T) {
	h := HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return InvalidField("/display_name", "Must hold at least one letter.")
	})
	rec := serve(h, httptest.NewRequest("PATCH", "/api/v1/users/me", nil))

	if rec.Code != 422 {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content type = %q", ct)
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["type"] != ProblemBase+"validation" || body["status"] != float64(422) {
		t.Fatalf("body = %v", body)
	}
	if body["request_id"] == "" || body["request_id"] != rec.Header().Get("X-Request-Id") {
		t.Fatalf("request_id %v does not match header %q", body["request_id"], rec.Header().Get("X-Request-Id"))
	}
	if body["instance"] != "/api/v1/users/me" {
		t.Fatalf("instance = %v", body["instance"])
	}
}

func TestUnexpectedErrorHidesText(t *testing.T) {
	h := HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return errTest("password=hunter2")
	})
	rec := serve(h, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func Test401CarriesWWWAuthenticate(t *testing.T) {
	h := HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return Problem(Unauthenticated, "")
	})
	rec := serve(h, httptest.NewRequest("GET", "/x", nil))
	if rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q", rec.Header().Get("WWW-Authenticate"))
	}
}

func TestRequestIDKeptOrReplaced(t *testing.T) {
	ok := HandlerFunc(func(w http.ResponseWriter, r *http.Request) error { return nil })
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "edge-request-0001")
	if got := serve(ok, req).Header().Get("X-Request-Id"); got != "edge-request-0001" {
		t.Fatalf("kept id = %q", got)
	}
	req.Header.Set("X-Request-Id", "bad id with spaces")
	if got := serve(ok, req).Header().Get("X-Request-Id"); got == "bad id with spaces" || len(got) < 8 {
		t.Fatalf("replaced id = %q", got)
	}
}

func TestClientIPFromHeader(t *testing.T) {
	var got string
	h := HandlerFunc(func(w http.ResponseWriter, r *http.Request) error { got = ClientIP(r.Context()); return nil })
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("CF-Connecting-IP", "203.0.113.7")
	serve(h, req)
	if got != "203.0.113.7" {
		t.Fatalf("ip = %q", got)
	}
	req.Header.Set("CF-Connecting-IP", "not-an-ip")
	serve(h, req)
	if got != "192.0.2.1" { // httptest's default RemoteAddr
		t.Fatalf("fallback ip = %q", got)
	}
}

func TestIfMatch(t *testing.T) {
	tag := ETag("id", time.Unix(100, 0))
	req := httptest.NewRequest("PATCH", "/", nil)
	if e, _ := CheckIfMatch(req, tag).(*Error); e == nil || e.Kind != PreconditionRequired {
		t.Fatalf("missing If-Match: %v", e)
	}
	req.Header.Set("If-Match", `"stale"`)
	if e, _ := CheckIfMatch(req, tag).(*Error); e == nil || e.Kind != PreconditionFailed {
		t.Fatalf("stale If-Match: %v", e)
	}
	req.Header.Set("If-Match", "W/"+tag)
	if CheckIfMatch(req, tag) == nil {
		t.Fatal("a weak tag matched")
	}
	req.Header.Set("If-Match", tag)
	if err := CheckIfMatch(req, tag); err != nil {
		t.Fatalf("current tag refused: %v", err)
	}
	if ETag("id", time.Unix(100, 0)) == ETag("id", time.Unix(101, 0)) {
		t.Fatal("ETag did not change with updated_at")
	}
}

func TestCursorRoundTripAndBinding(t *testing.T) {
	p := NewPager([]byte("secret"))
	req := httptest.NewRequest("GET", "/courses", nil)
	pg, err := p.Parse(req, "courses|q=", 100)
	if err != nil || pg.Limit != DefaultLimit || pg.After != nil {
		t.Fatalf("first page: %+v %v", pg, err)
	}
	c := p.Cursor(pg, []string{"Signals", "id-1"})

	req = httptest.NewRequest("GET", "/courses?cursor="+c, nil)
	pg2, err := p.Parse(req, "courses|q=", 100)
	if err != nil || len(pg2.After) != 2 || pg2.After[0] != "Signals" {
		t.Fatalf("second page: %+v %v", pg2, err)
	}

	if _, err := p.Parse(req, "courses|q=other", 100); err == nil {
		t.Fatal("cursor accepted with another filter")
	}
	flip := "A"
	if c[5] == 'A' {
		flip = "B"
	}
	tampered := httptest.NewRequest("GET", "/courses?cursor="+c[:5]+flip+c[6:], nil)
	if _, err := p.Parse(tampered, "courses|q=", 100); err == nil {
		t.Fatal("tampered cursor accepted")
	}
	p.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if _, err := p.Parse(req, "courses|q=", 100); err == nil {
		t.Fatal("expired cursor accepted")
	}
}

func TestLimitRules(t *testing.T) {
	p := NewPager([]byte("s"))
	for _, c := range []struct {
		q   string
		max int
		ok  bool
	}{
		{"limit=5", 100, true},
		{"limit=100", 100, true},
		{"limit=101", 100, false},
		{"limit=60", 50, false},
		{"limit=0", 100, false},
		{"limit=abc", 100, false},
	} {
		_, err := p.Parse(httptest.NewRequest("GET", "/?"+c.q, nil), "b", c.max)
		if (err == nil) != c.ok {
			t.Errorf("%s with max %d: err = %v", c.q, c.max, err)
		}
	}
	// page_size_max can only lower the ceiling.
	pg, _ := p.Parse(httptest.NewRequest("GET", "/?limit=100", nil), "b", 500)
	if pg.Limit != 100 {
		t.Fatalf("limit = %d", pg.Limit)
	}
}

func TestFinish(t *testing.T) {
	p := NewPager([]byte("s"))
	pg := Page{Limit: 2}
	l := Finish(p, pg, []int{1, 2, 3}, func(i int) []string { return []string{"k"} })
	if len(l.Items) != 2 || l.NextCursor == nil {
		t.Fatalf("got %+v", l)
	}
	l = Finish(p, pg, []int{1}, func(i int) []string { return nil })
	if len(l.Items) != 1 || l.NextCursor != nil {
		t.Fatalf("last page: %+v", l)
	}
	l = Finish[int](p, pg, nil, nil)
	b, _ := json.Marshal(l)
	if string(b) != `{"items":[],"next_cursor":null}` {
		t.Fatalf("empty list = %s", b)
	}
}
