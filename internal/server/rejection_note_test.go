package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// fakeForum makes one thread for a key, as the real one does.
type fakeForum struct {
	mu     sync.Mutex
	down   bool
	lose   bool              // makes the thread, but the answer is lost
	bodies map[string]string // by key
}

func (f *fakeForum) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	b, _ := io.ReadAll(r.Body)
	key := r.Header.Get("Idempotency-Key")
	if was, ok := f.bodies[key]; ok && was != string(b) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	f.bodies[key] = string(b)
	if f.lose {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"ref": "NOTE-2027-000001"}`)
}

// A rejected Run gives one note, to its authors and to no one else, also if the forum is
// down or its answer is lost. It needs Core's queue_rejection_note.
func TestRejectionNote(t *testing.T) {
	e := setup(t)
	e.exec(`DELETE FROM job WHERE kind = $1`, jobs.RunRejectionNote) // what other tests left
	slug, _, _, _ := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	author, moderator := e.user("author"), e.user("mod")
	authorID, moderatorID := e.onboard(author), e.onboard(moderator)
	e.grant(authorID, "author", "course", courseID)
	e.grant(moderatorID, "course_moderator", "course", courseID)
	// They may write the Run as well, and come before the author in order.
	e.exec(`WITH u AS (INSERT INTO app_user (id, oidc_subject, email, onboarding_ends_at)
			SELECT ('00000000-0000-4000-8000-' || $1::text || lpad(i::text, 4, '0'))::uuid, 'adm|' || $1::text || i, 'adm' || i || '@' || $1::text || '.test', now()
			  FROM generate_series(1, 55) i RETURNING id)
		INSERT INTO role_grant (user_id, role_id, scope_type, scope_id) SELECT u.id, r.id, 'org', $2 FROM u, role r WHERE r.name = 'org_admin'`, e.tag, orgID)
	r := e.do("POST", "/courses/"+slug+"/runs", author, "application/json", `{"name": "Noted"}`)
	e.expect(r, 201, "")
	run := r.body["short"].(string)
	// It returns the new Job. One is queued only if the Run was rejected.
	reject := func(reason string) string {
		t.Helper()
		e.expect(e.do("POST", "/runs/"+run+"/reject", moderator, "application/json", `{"reason": "early"}`), 409, "invalid-transition")
		e.expect(e.do("POST", "/runs/"+run+"/submit", author, "", ""), 200, "")
		e.expect(e.do("POST", "/runs/"+run+"/reject", moderator, "application/json", `{"reason": "`+reason+`"}`), 200, "")
		return e.scalar(`SELECT min(id::text) FROM job WHERE kind = $1 AND attempts = 0 HAVING count(*) = 1`, jobs.RunRejectionNote)
	}

	forum := &fakeForum{down: true, bodies: map[string]string{}}
	srv := httptest.NewServer(forum)
	t.Cleanup(srv.Close)
	queue := worker.Queue{Pool: e.workerPool(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Poll: 20 * time.Millisecond,
		Handlers: map[string]worker.Handler{jobs.RunRejectionNote: worker.RejectionNote{URL: srv.URL, Token: "x"}.Do}}
	q := &queueEnv{e, queue, author}
	// The next try is due at once.
	due := func(id string) {
		t.Helper()
		e.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
			UPDATE job SET updated_at = now() - interval '1 hour' WHERE id = '` + id + `'; END $$`)
	}

	first := reject("Week 3")
	q.run(first, "queued 1")
	e.exec(`UPDATE job SET attempts = 30 WHERE id = $1`, first) // it does not give up after the third
	due(first)
	q.run(first, "queued 31")
	forum.mu.Lock()
	forum.down, forum.lose = false, true
	forum.mu.Unlock()
	due(first)
	q.run(first, "queued 32")
	forum.mu.Lock()
	forum.lose = false
	forum.mu.Unlock()
	due(first)
	q.run(first, "succeeded 33")
	second := reject("Week 4")
	q.run(second, "succeeded 1")

	forum.mu.Lock()
	defer forum.mu.Unlock()
	if len(forum.bodies) != 2 {
		t.Fatalf("threads = %d, want 2", len(forum.bodies))
	}
	for id, reason := range map[string]string{first: "Week 3", second: "Week 4"} {
		var note struct {
			Run, Author, Title, Body string
			Audience                 []string
		}
		if err := json.Unmarshal([]byte(forum.bodies[id]), &note); err != nil {
			t.Fatal(err)
		}
		if note.Author != moderatorID || len(note.Audience) != 1 || note.Audience[0] != authorID ||
			!strings.Contains(note.Title, run) || !strings.HasSuffix(note.Body, "Reason: "+reason) {
			t.Errorf("note of %q: %+v", reason, note)
		}
	}
	r = e.do("GET", "/jobs/"+first, moderator, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, "NOTE-2027-000001") || strings.Contains(r.raw, "Week 3") {
		t.Errorf("job = %s", r.raw)
	}
}
