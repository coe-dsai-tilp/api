package web

import (
	"encoding/json"
	"strconv"
	"testing"
)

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
		}
	}
}

func TestKeyset(t *testing.T) {
	allowed := map[string]SortKey{"title": {Expr: "c.title", Type: "text"}, "at": {Expr: "c.at", Type: "timestamptz"}}
	keys, err := ParseSort([]string{"-at", "title"}, allowed, "title", "c.id::text")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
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
	}
}
