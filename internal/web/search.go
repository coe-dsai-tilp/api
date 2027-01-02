package web

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/ist"
)

// The filter and sort grammar of the search calls (api.md section 1, Search).

// SearchBody is the body of a POST .../search.
type SearchBody struct {
	Filter map[string]json.RawMessage `json:"filter"`
	Sort   []string                   `json:"sort"`
	Limit  *int                       `json:"limit"`
	Cursor *string                    `json:"cursor"`
}

// EqOrIn reads "value" or {"in": [values]}, at most 100.
func EqOrIn(raw json.RawMessage) ([]string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) == nil && s != nil {
		return []string{*s}, true
	}
	var in map[string][]string
	if json.Unmarshal(raw, &in) != nil || len(in) != 1 || len(in["in"]) == 0 || len(in["in"]) > 100 {
		return nil, false
	}
	return in["in"], true
}

var rangeOps = map[string]string{"gte": ">=", "gt": ">", "lte": "<=", "lt": "<"}

// Bound is one side of a range: a SQL comparison and a time.
type Bound struct {
	Op string
	At time.Time
}

// TimeRange reads {"gte", "gt", "lte", "lt"}, any non-empty subset.
func TimeRange(raw json.RawMessage) ([]Bound, bool) {
	var m map[string]ist.Time
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil, false
	}
	var out []Bound
	for _, name := range []string{"gte", "gt", "lte", "lt"} {
		if t, ok := m[name]; ok && !t.IsZero() {
			out = append(out, Bound{Op: rangeOps[name], At: t.Time})
		}
	}
	return out, len(out) == len(m)
}

// SortKey is one column of a keyset order. Expr must never be null. Its
// value travels in the cursor as text and is cast back to Type.
type SortKey struct {
	Expr string
	Type string
	Desc bool
}

// ParseSort maps the sort list ("-" means descending) to keys. An empty list
// takes def. Ties are broken by the id, which the caller's expression gives.
func ParseSort(sort []string, allowed map[string]SortKey, def, id string) ([]SortKey, error) {
	if len(sort) == 0 {
		sort = []string{def}
	}
	var out []SortKey
	seen := []string{}
	for _, s := range sort {
		name, desc := strings.CutPrefix(s, "-")
		k, ok := allowed[name]
		if !ok || slices.Contains(seen, name) {
			return nil, InvalidField("/sort", "Not a sortable field here, or given twice: %s", s)
		}
		seen = append(seen, name)
		k.Desc = desc
		out = append(out, k)
	}
	return append(out, SortKey{Expr: id, Type: "text"}), nil
}

// Keyset builds the ORDER BY list, the select list whose text values make
// the cursor, and the condition that resumes after the cursor values ("" on
// the first page). arg adds a query argument and returns its placeholder.
func Keyset(keys []SortKey, after []string, arg func(any) string) (order, columns, cond string, err error) {
	var orders, cols, ors, equal []string
	if after != nil && len(after) != len(keys) {
		return "", "", "", InvalidField("/cursor", "The cursor is not valid for this list.")
	}
	for i, k := range keys {
		dir, cmp := "ASC", ">"
		if k.Desc {
			dir, cmp = "DESC", "<"
		}
		orders = append(orders, k.Expr+" "+dir)
		cols = append(cols, "("+k.Expr+")::text AS k"+strconv.Itoa(i))
		if after != nil {
			p := arg(after[i]) + "::text::" + k.Type
			ors = append(ors, "("+strings.Join(append(slices.Clone(equal), k.Expr+" "+cmp+" "+p), " AND ")+")")
			equal = append(equal, k.Expr+" = "+p)
		}
	}
	if after != nil {
		cond = "(" + strings.Join(ors, " OR ") + ")"
	}
	return strings.Join(orders, ", "), strings.Join(cols, ", "), cond, nil
}
