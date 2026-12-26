package server

import "testing"

// The progress summary leaves out the items that are hidden in the manifest,
// also one that was done before it was hidden.
func TestProgressSummarySkipsHiddenItems(t *testing.T) {
	e := setup(t)
	_, open, _, _ := e.fixtures()
	learner := e.user("learner")
	e.onboardMemberC(learner)
	r := e.do("POST", "/runs/"+open+"/enrolments", learner, "", "")
	e.expect(r, 201, "")
	enrolment := "/enrolments/" + r.body["id"].(string)
	id := e.scalar(`SELECT run_id::text FROM enrolment WHERE id = $1`, r.body["id"])

	// A new revision of the same three items. The flags of the last one change.
	revise := func(flags string) {
		t.Helper()
		e.exec(`UPDATE run SET current_rev = current_rev + 1, revisions = revisions || jsonb_build_array(jsonb_build_object(
			'rev_no', current_rev + 1, 'item_ids', '["x-01", "x-02", "x-03"]'::jsonb,
			'manifest', jsonb_build_object('items', jsonb_build_array(jsonb_build_object('item_id', 'x-03', 'flags', $2::jsonb))))) WHERE id = $1`, id, flags)
	}
	expect := func(done, inProgress, total float64) {
		t.Helper()
		one := e.do("GET", enrolment, learner, "", "")
		e.expect(one, 200, "")
		list := e.do("GET", "/users/me/enrolments", learner, "", "")
		e.expect(list, 200, "")
		for _, got := range []any{one.body["progress_summary"], list.body["items"].([]any)[0].(map[string]any)["progress_summary"]} {
			s := got.(map[string]any)
			if s["done"] != done || s["in_progress"] != inProgress || s["total"] != total {
				t.Fatalf("progress_summary = %v, want done %v, in_progress %v, total %v", s, done, inProgress, total)
			}
		}
	}

	revise(`{}`)
	expect(0, 0, 3)
	e.exec(`INSERT INTO progress (enrolment_id, item_id, state) SELECT id, i, s FROM enrolment,
		(VALUES ('x-01', 'done'), ('x-02', 'in_progress'), ('x-03', 'done')) v (i, s) WHERE run_id = $1`, id)
	expect(2, 1, 3)
	revise(`{"hidden": true}`)
	expect(1, 1, 2)
}
