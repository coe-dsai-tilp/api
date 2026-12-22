package catalogue

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/coe-dsai-tilp/api/internal/web"
)

var allRunStatuses = []string{"draft", "submitted", "scheduled", "enrolling", "running", "closed", "archived", "suspended"}
<<<<<<< HEAD

var runRangeFields = []string{"starts_at", "ends_at", "enrol_opens_at", "enrol_closes_at"}

// SearchCourses is POST /courses/search (api.md sections 1 and 5.3). The Run
// filters match a Course when one Run meets all of them. draft, submitted
// and suspended Runs never match, whoever asks.
=======
var runRangeFields = []string{"starts_at", "ends_at", "enrol_opens_at", "enrol_closes_at"}

// SearchCourses is the public course search. Run filters must match a single
// public Run; draft, submitted and suspended Runs never appear in results.
>>>>>>> 19b169b (24 bugs rectified)
func (h *Handlers) SearchCourses(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var body web.SearchBody
	if _, err := web.ReadBody(r, &body, true, web.MediaJSON); err != nil {
		return err
	}
<<<<<<< HEAD

	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	bad := func(field, msg string) error { return web.InvalidField("/filter/"+field, "%s", msg) }

	statuses := CurrentStatuses
	var courseConds, runConds []string
	// Sorted, so the arguments and the cursor binding are stable.
=======
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	bad := func(field, msg string) error {
		return web.InvalidField("/filter/"+field, "%s", msg)
	}
	statuses := CurrentStatuses
	var courseConds, runConds []string
>>>>>>> 19b169b (24 bugs rectified)
	names := make([]string, 0, len(body.Filter))
	for k := range body.Filter {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		v := body.Filter[k]
		switch {
		case k == "org":
			ids, ok := web.EqOrIn(v)
			if !ok || slices.ContainsFunc(ids, func(id string) bool { return !IsUUID(id) }) {
				return bad(k, `An Org id, or {"in": [ids]}.`)
			}
			courseConds = append(courseConds, "c.org_id = ANY("+arg(ids)+"::uuid[])")
		case k == "q":
			var q string
			if json.Unmarshal(v, &q) != nil || strings.TrimSpace(q) == "" || len(q) > 200 {
				return bad(k, "A string of 1 to 200 characters.")
			}
			p := arg(likePattern(strings.TrimSpace(q)))
			courseConds = append(courseConds, "(c.title ILIKE "+p+" OR c.summary ILIKE "+p+")")
		case k == "run_status":
			asked, ok := web.EqOrIn(v)
			if !ok || slices.ContainsFunc(asked, func(s string) bool { return !slices.Contains(allRunStatuses, s) }) {
				return bad(k, `A Run status, or {"in": [statuses]}.`)
			}
			statuses = []string{}
			for _, s := range asked {
				if isPublicStatus(s) {
					statuses = append(statuses, s)
				}
			}
		case slices.Contains(runRangeFields, k):
			bounds, ok := web.TimeRange(v)
			if !ok {
				return bad(k, `A range such as {"gte": "2027-01-01T00:00:00+05:30"}, with offsets.`)
			}
<<<<<<< HEAD
			// k is one of the fixed column names above.
=======
>>>>>>> 19b169b (24 bugs rectified)
			for _, b := range bounds {
				runConds = append(runConds, "ru."+k+" "+b.Op+" "+arg(b.At))
			}
		default:
			return bad(k, "Not a filter field of this search.")
		}
	}
	runWhere := "ru.course_id = c.id AND ru.status = ANY(" + arg(statuses) + ")"
	for _, cond := range runConds {
		runWhere += " AND " + cond
	}
	courseConds = append(courseConds, "EXISTS (SELECT 1 FROM run ru WHERE "+runWhere+")")

<<<<<<< HEAD
	// starts_at sorts by the earliest matching Run _(assumed)_; a Course
	// whose Runs have none sorts last.
=======
>>>>>>> 19b169b (24 bugs rectified)
	keys, err := web.ParseSort(body.Sort, map[string]web.SortKey{
		"title":      {Expr: "c.title", Type: "text"},
		"created_at": {Expr: "c.created_at", Type: "timestamptz"},
		"starts_at":  {Expr: "coalesce((SELECT min(ru.starts_at) FROM run ru WHERE " + runWhere + "), 'infinity')", Type: "timestamptz"},
	}, "title", "c.id::text")
	if err != nil {
		return err
	}
	canon, _ := json.Marshal([]any{body.Filter, body.Sort})
	pg, err := h.bodyPage(r, body, "courses-search|"+string(canon))
	if err != nil {
		return err
	}
	order, columns, after, err := web.Keyset(keys, pg.After, arg)
	if err != nil {
		return err
	}
	if after != "" {
		courseConds = append(courseConds, after)
	}
	rows, err := h.Pool.Query(ctx, `SELECT `+columns+` FROM course c WHERE `+
		strings.Join(courseConds, " AND ")+` ORDER BY `+order+` LIMIT `+arg(pg.Limit+1), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
<<<<<<< HEAD
	var found [][]string // the key values; the last one is the Course id
=======
	var found [][]string
>>>>>>> 19b169b (24 bugs rectified)
	for rows.Next() {
		vals := make([]string, len(keys))
		dest := make([]any, len(keys))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		found = append(found, vals)
	}
	if err := rows.Err(); err != nil {
		return err
	}
<<<<<<< HEAD

=======
>>>>>>> 19b169b (24 bugs rectified)
	page := web.Finish(h.Pager, pg, found, func(k []string) []string { return k })
	courses := make([]*courseJSON, 0, len(page.Items))
	for _, k := range page.Items {
		c, err := scanCourse(h.Pool.QueryRow(ctx, courseSelect+` WHERE c.id = $1`, k[len(k)-1]))
		if err != nil {
			return err
		}
		courses = append(courses, c)
	}
	if err := h.attachCurrentRuns(ctx, courses); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[*courseJSON]{Items: courses, NextCursor: page.NextCursor})
}
