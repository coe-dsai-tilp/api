package web

import (
	"encoding/json"
	"strconv"
	"testing"
)

<<<<<<< HEAD
func TestEqOrInAndRange(t *testing.T) {
	for raw, want := range map[string]int{`"a"`: 1, `{"in":["a","b"]}`: 2, `null`: 0, `{"in":[]}`: 0, `{"eq":["a"]}`: 0, `1`: 0} {
		got, ok := EqOrIn(json.RawMessage(raw))
		if ok != (want > 0) || len(got) != want {
			t.Errorf("EqOrIn(%s) = %v, %v", raw, got, ok)
		}
	}
	for raw, want := range map[string]int{
		`{"gte":"2027-01-01T00:00:00+05:30","lt":"2027-02-01T00:00:00+05:30"}`: 2,
		`{}`: 0, `{"eq":"2027-01-01T00:00:00+05:30"}`: 0, `{"gte":"2027-01-01T00:00:00"}`: 0, `{"gte":null}`: 0,
	} {
		got, ok := TimeRange(json.RawMessage(raw))
		if ok != (want > 0) || (ok && len(got) != want) {
			t.Errorf("TimeRange(%s) = %v, %v", raw, got, ok)
=======
func TestEqOrIn(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
		ok   bool
	}{
		{`"x"`, 1, true},
		{`{"in":["x","y"]}`, 2, true},
		{`{"in":[]}`, 0, false},
		{`{"eq":"x"}`, 0, false},
		{`null`, 0, false},
	} {
		got, ok := EqOrIn(json.RawMessage(tc.raw))
		if ok != tc.ok || len(got) != tc.want {
			t.Errorf("EqOrIn(%s) = %v, %v; want len %d, %v", tc.raw, got, ok, tc.want, tc.ok)
>>>>>>> 19b169b (24 bugs rectified)
		}
	}
}

<<<<<<< HEAD
func TestKeyset(t *testing.T) {
	allowed := map[string]SortKey{"title": {Expr: "c.title", Type: "text"}, "at": {Expr: "c.at", Type: "timestamptz"}}
	keys, err := ParseSort([]string{"-at", "title"}, allowed, "title", "c.id::text")
=======
func TestSearchSortAndKeyset(t *testing.T) {
	keys, err := ParseSort([]string{"-created_at", "title"},
		map[string]SortKey{
			"created_at": {Expr: "c.created_at", Type: "timestamptz"},
			"title":      {Expr: "c.title", Type: "text"},
		}, "title", "c.id::text")
>>>>>>> 19b169b (24 bugs rectified)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
<<<<<<< HEAD
	order, _, cond, err := Keyset(keys, []string{"x", "y", "z"}, func(any) string { n++; return "$" + strconv.Itoa(n) })
	if err != nil {
		t.Fatal(err)
	}
	if want := "c.at DESC, c.title ASC, c.id::text ASC"; order != want {
		t.Errorf("order = %q", order)
	}
	want := "((c.at < $1::text::timestamptz) OR (c.at = $1::text::timestamptz AND c.title > $2::text::text)" +
		" OR (c.at = $1::text::timestamptz AND c.title = $2::text::text AND c.id::text > $3::text::text))"
	if cond != want {
		t.Errorf("cond = %q", cond)
	}
	for _, bad := range [][]string{{"nope"}, {"at", "-at"}} {
		if _, err := ParseSort(bad, allowed, "title", "c.id"); err == nil {
			t.Errorf("ParseSort(%v) passed", bad)
		}
=======
	order, _, cond, err := Keyset(keys, []string{"2026-01-01T00:00:00Z", "A", "id"}, func(any) string {
		n++
		return "$" + strconv.Itoa(n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if order != "c.created_at DESC, c.title ASC, c.id::text ASC" {
		t.Errorf("order = %q", order)
	}
	if cond == "" || n != 3 {
		t.Errorf("keyset condition = %q, args = %d", cond, n)
	}
	if _, err := ParseSort([]string{"unknown"}, map[string]SortKey{"title": {Expr: "c.title", Type: "text"}}, "title", "c.id::text"); err == nil {
		t.Fatal("unknown sort unexpectedly accepted")
>>>>>>> 19b169b (24 bugs rectified)
	}
}
