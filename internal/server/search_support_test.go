package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// learner enrols a new User in the open fixture Run, which has started.
func (e *env) learner(name string) (token, run, enrolment string) {
	e.t.Helper()
	_, run, _, _ = e.fixtures()
	token = e.user(name)
	e.onboard(token)
	r := e.do("POST", "/runs/"+run+"/enrolments", token, "", "")
	e.expect(r, 201, "")
	enrolment = r.body["id"].(string)
	e.exec(`UPDATE run SET starts_at = now() - interval '1 hour', certificate_rules = '{}'
		WHERE id = (SELECT run_id FROM enrolment WHERE id = $1)`, enrolment)
	return token, run, enrolment
}

// wantCompletedOnce checks one AuditEvent, by the learner and with the
// request's id, and one certificate Job.
func (e *env) wantCompletedOnce(enrolment string) {
	e.t.Helper()
	if s := e.scalar(`SELECT status FROM enrolment WHERE id = $1`, enrolment); s != "completed" {
		e.t.Fatalf("status = %s", s)
	}
	if n := e.scalar(`SELECT count(*)::text || '/' || count(a.request_id) || '/' || count(a.org_id) || '/' || count(a.run_id)
		FROM audit_event a JOIN enrolment n ON n.id = $1 AND a.actor_user_id = n.user_id
		WHERE a.action = 'enrolment.complete' AND a.object_id::text = $1::text`, enrolment); n != "1/1/1/1" {
		e.t.Fatalf("enrolment.complete events = %s, want 1/1/1/1", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM job WHERE kind = 'certificate.issue' AND params->>'enrolment_id' = $1`, enrolment); n != "1" {
		e.t.Fatalf("certificate jobs = %s, want 1", n)
	}
}

func TestCompletionIsAuditedOnce(t *testing.T) {
	t.Run("explicit", func(t *testing.T) {
		e := setup(t)
		u, _, id := e.learner("explicit")
		e.expect(e.do("POST", "/enrolments/"+id+"/complete", u, "application/json", `{"mark_items_done":true}`), 200, "")
		e.wantCompletedOnce(id)
		if n := e.scalar(`SELECT count(*)::text FROM progress WHERE enrolment_id = $1 AND state = 'done'`, id); n != "2" {
			t.Fatalf("items done = %s, want 2", n)
		}
		e.expect(e.do("POST", "/enrolments/"+id+"/complete", u, "application/json", `{}`), 409, "invalid-transition")
		e.wantCompletedOnce(id)
	})
	t.Run("last items at the same time", func(t *testing.T) {
		e := setup(t)
		u, run, id := e.learner("together")
		// Both items, each sent twice, as by two tabs that retry.
		var wg sync.WaitGroup
		got := make([]resp, 4)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i] = e.do("PUT", fmt.Sprintf("/enrolments/%s/progress/%s-0%d", id, run, i%2+1), u, "application/json", `{"state":"done"}`)
			}()
		}
		wg.Wait()
		for _, r := range got {
			e.expect(r, 200, "")
		}
		e.wantCompletedOnce(id)
	})
}

// Marking an item done and completing at the same moment must not wait for each
// other in the database, which would end one of them with a 500. The test holds
// the second item, so that Complete stops halfway while the other request comes in.
func TestCompleteWhileMarkingDone(t *testing.T) {
	e := setup(t)
	u, run, id := e.learner("both")
	put := func(item int, state string) resp {
		return e.do("PUT", fmt.Sprintf("/enrolments/%s/progress/%s-0%d", id, run, item), u, "application/json", `{"state":"`+state+`"}`)
	}
	e.expect(put(1, "in_progress"), 200, "")
	e.expect(put(2, "in_progress"), 200, "")

	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM progress WHERE enrolment_id = $1 AND item_id = $2 FOR UPDATE`, id, run+"-02"); err != nil {
		t.Fatal(err)
	}
	// waiting returns once n requests wait for a lock.
	waiting := func(n string) {
		t.Helper()
		for range 200 {
			if e.scalar(`SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == n {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("not %s requests waiting", n)
	}
	completed, marked := make(chan resp, 1), make(chan resp, 1)
	go func() {
		completed <- e.do("POST", "/enrolments/"+id+"/complete", u, "application/json", `{"mark_items_done":true}`)
	}()
	waiting("1")
	go func() { marked <- put(1, "done") }()
	waiting("2")
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.expect(<-completed, 200, "")
	e.expect(<-marked, 200, "")
	e.wantCompletedOnce(id)
}

func TestCompletionRefused(t *testing.T) {
	e := setup(t)
	u, run, id := e.learner("refused")
	other := e.user("other")
	e.onboard(other)
	e.expect(e.do("POST", "/enrolments/"+id+"/complete", other, "application/json", `{}`), 404, "not-found")

	// A suspended Run is 404 to a learner. No progress is left behind.
	e.exec(`UPDATE run SET meta = meta || '{"suspended_from": "enrolling"}', status = 'suspended' WHERE id = (SELECT run_id FROM enrolment WHERE id = $1)`, id)
	e.expect(e.do("POST", "/enrolments/"+id+"/complete", u, "application/json", `{"mark_items_done":true}`), 404, "not-found")
	e.expect(e.do("PUT", "/enrolments/"+id+"/progress/"+run+"-01", u, "application/json", `{"state":"done"}`), 404, "not-found")
	if s := e.scalar(`SELECT status || (SELECT count(*) FROM progress WHERE enrolment_id = $1) FROM enrolment WHERE id = $1`, id); s != "enrolled0" {
		t.Fatalf("after refusals: %s", s)
	}
}

func TestSearchCredentialAndRunSettings(t *testing.T) {
	e := setup(t)
	slug, open, later, draft := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	runID := func(short string) string {
		return e.scalar(`SELECT id::text FROM run WHERE course_id = $1 AND code = $2`, courseID, short[4:])
	}
	openID, laterID, draftID := runID(open), runID(later), runID(draft)
	const path = "/internal/runs/settings"
	get := func(query string) resp { return e.doInternal("GET", path+query, searchToken, "", "") }

	// Only search may ask, and search may ask for nothing else.
	u := e.user("curious")
	e.onboard(u)
	e.expect(e.doInternal("GET", path, "", "", ""), 401, "unauthenticated")
	e.expect(e.doInternal("GET", path, u, "", ""), 401, "unauthenticated")
	e.expect(e.doInternal("GET", path, forumToken, "", ""), 403, "forbidden")
	e.expect(e.doInternal("GET", path, contentToken, "", ""), 403, "forbidden")
	e.expect(e.doInternal("GET", "/internal/runs/"+open+"/scope", searchToken, "", ""), 403, "forbidden")
	e.expect(e.doInternal("POST", "/internal/notices", searchToken, "application/json", `{}`), 403, "forbidden")
	e.expect(e.doInternal("GET", "/internal/gated-auth", searchToken, "", ""), 403, "forbidden")
	e.expect(e.do("POST", "/users/lookup", searchToken, "application/json", `{"ids":[]}`), 403, "forbidden")
	e.expect(e.do("GET", "/users/me", searchToken, "", ""), 401, "unauthenticated")

	for _, bad := range []string{"?ids=", "?ids=" + open, "?ids=" + openID + ",", "?items=true", "?ids=" + openID + "&items=yes",
		"?ids=" + strings.Repeat(openID+",", 100) + openID} {
		e.expect(get(bad), 422, "validation")
	}

	e.exec(`UPDATE run SET meta = meta || '{"suspended_from": "enrolling"}', status = 'suspended', access_mode = 'open', access_audience = 'all' WHERE id = $1`, openID)
	e.exec(`UPDATE run SET revisions = jsonb_build_array(jsonb_build_object('rev_no', 1,
		'item_ids', jsonb_build_array($2::text, $3::text),
		'manifest', jsonb_build_object('items', jsonb_build_array(jsonb_build_object('item_id', $2::text, 'title', 'Loops', 'kind', 'pdf', 'path', 'week1/loops.pdf',
			'flags', jsonb_build_object('hidden', true)))),
		's3_prefix', 'runs/x/job-1/',
		'schedule', jsonb_build_object($3::text, jsonb_build_object('starts_at', '2027-02-01T04:30:00Z')))) WHERE id = $1`,
		draftID, draft+"-01", draft+"-02")
	e.exec(`UPDATE run SET current_rev = 1 WHERE id = $1`, draftID)

	byID := func(r resp) map[string]map[string]any {
		e.expect(r, 200, "")
		at, err := time.Parse(time.RFC3339Nano, r.body["checked_at"].(string))
		if err != nil || time.Since(at).Abs() > time.Minute {
			t.Fatalf("checked_at %v: %v", r.body["checked_at"], err)
		}
		out := map[string]map[string]any{}
		for _, x := range r.body["runs"].([]any) {
			m := x.(map[string]any)
			out[m["run_id"].(string)] = m
		}
		return out
	}

	// All Runs, in every status, and without their lessons.
	all := byID(get(""))
	for id, status := range map[string]string{openID: "suspended", laterID: "scheduled", draftID: "draft"} {
		if all[id] == nil || all[id]["status"] != status || all[id]["course_id"] != courseID || all[id]["org_id"] != orgID {
			t.Fatalf("run %s: %v, want %s", id, all[id], status)
		}
		for _, name := range []string{"items", "s3_prefix", "course_title"} {
			if _, has := all[id][name]; has {
				t.Fatalf("%s without items=true", name)
			}
		}
	}
	if o := all[openID]; o["access_mode"] != "open" || o["access_audience"] != "all" || o["current_rev"] != 1.0 || o["starts_at"] == nil {
		t.Fatalf("settings: %v", o)
	}

	// Named Runs only. An unknown one is left out.
	r := get("?items=true&ids=" + draftID + ",00000000-0000-4000-8000-000000000000")
	some := byID(r)
	if len(some) != 1 || some[draftID] == nil || some[draftID]["starts_at"] != nil {
		t.Fatalf("named runs: %s", r.raw)
	}
	want := fmt.Sprintf(`"items":[{"item_id":"%[1]s-01","title":"Loops","kind":"pdf","path":"week1/loops.pdf","flags":{"teaser":false,"preview":false,"hidden":true},"starts_at":null},`+
		`{"item_id":"%[1]s-02","title":"","kind":"","path":"","flags":{"teaser":false,"preview":false,"hidden":false},"starts_at":"2027-02-01T10:00:00+05:30"}]`, draft)
	if !strings.Contains(r.raw, want) {
		t.Fatalf("items: %s\nwant %s", r.raw, want)
	}
	title := e.scalar(`SELECT title FROM course WHERE id = $1`, courseID)
	if d := some[draftID]; d["s3_prefix"] != "runs/x/job-1/" || d["course_title"] != title {
		t.Fatalf("files: %v", d)
	}
	// Where a revision names no folder, it is the one by its number.
	if d := byID(get("?items=true&ids=" + openID))[openID]; d["s3_prefix"] != "runs/"+openID+"/1/" {
		t.Fatalf("no folder: %v", d)
	}
}
