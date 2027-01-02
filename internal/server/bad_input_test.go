package server

import (
	"strings"
	"testing"
)

// Values that PostgreSQL cannot take are refused, and are not a 500.
func TestValuesTheDatabaseCannotTake(t *testing.T) {
	e := setup(t)
	slug, open, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	author, admin, learner := e.user("author"), e.user("admin"), e.user("learner")
	e.grant(e.onboard(author), "author", "course", courseID)
	e.grant(e.onboard(admin), "org_admin", "org", orgID)
	e.onboard(learner)

	for _, c := range []struct{ path, problem string }{
		{"/courses?q=a%00b", "validation"},
		{"/courses?q=%ff", "validation"},
		{"/courses?q=a%2500b", ""}, // the text "%00" is fine
		{"/courses/a%00b", "not-found"},
		{"/runs/%00", "not-found"},
	} {
		want := map[string]int{"": 200, "validation": 422, "not-found": 404}[c.problem]
		e.expect(e.do("GET", c.path, author, "", ""), want, c.problem)
	}

	runs := "/courses/" + slug + "/runs"
	post := func(path, token, body, pointer string) {
		t.Helper()
		r := e.do("POST", path, token, "application/json", body)
		e.expect(r, 422, "validation")
		if !strings.Contains(r.raw, `"`+pointer+`"`) {
			t.Fatalf("want pointer %s: %s", pointer, r.raw)
		}
	}
	post("/users/search", admin, `{"email": "a\u0000@example.org"}`, "/email")
	post(runs, author, `{"name": "a\u0000b"}`, "/name")
	post(runs, author, `{"name": "X", "meta": {"a": ["b", "\u0000"]}}`, "/meta/a/1")
	post(runs, author, `{"name": "X", "capacity": 2147483648}`, "/capacity")
	post(runs, author, `{"name": "X", "capacity": 99999999999999999999}`, "/capacity")
	for _, rules := range []string{`"\ud800"`, `"\udc00"`, `"\ud800\u0041"`, "\"\xff\""} {
		post(runs, author, `{"name": "X", "certificate_rules": {"a": `+rules+`}}`, "errors")
	}
	e.expect(e.do("POST", runs, author, "application/json",
		`{"name": "X", "certificate_rules": {"a": "\ud83d\ude00 \\ud800 é"}}`), 201, "")
	e.expect(e.do("GET", "/runs/"+open+"/revisions/2147483648", author, "", ""), 404, "not-found")
	e.expect(e.do("POST", runs, author, "application/json", `{"name": "a\\u0000b", "capacity": 2147483647}`), 201, "")

	r := e.do("GET", "/runs/"+open, author, "", "")
	e.expect(e.do("PATCH", "/runs/"+open, author, "application/merge-patch+json", `{"capacity": 2147483648}`,
		"If-Match", r.header.Get("ETag")), 422, "validation")

	r = e.do("POST", "/runs/"+open+"/enrolments", learner, "", "")
	e.expect(r, 201, "")
	item := strings.TrimSuffix(open, "-001") + "-001-01"
	e.expect(e.do("PUT", "/enrolments/"+r.body["id"].(string)+"/progress/"+item, learner, "application/json",
		`{"state": "in_progress", "last_position": 2147483648}`), 422, "validation")
	e.expect(e.do("GET", "/courses/"+slug+"/question-bank/versions/2147483648", author, "", ""), 404, "not-found")
}
