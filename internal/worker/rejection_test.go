package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coe-dsai-tilp/api/internal/web"
)

func rejectionJob() Job {
	run, by := "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	return Job{ID: "00000000-0000-4000-8000-000000000003", Kind: "run.rejection_note", RunID: &run, CreatedBy: &by,
		Params: json.RawMessage(`{"run_short": "abc-001", "run_name": "Jan", "reason": "Week 3", "audience": ["00000000-0000-4000-8000-000000000004"]}`)}
}

// What follows from each answer of the forum.
func TestRejectionNoteAnswers(t *testing.T) {
	problem := func(kind string) string { return `{"type": "https://x.test/problems/` + kind + `"}` }
	for _, c := range []struct {
		status int
		body   string
		want   string // the thread, "again" or "failed"
	}{
		{201, `{"ref": "NOTE-2027-000001", "type": "staff_note"}`, "NOTE-2027-000001"},
		{201, `<html>`, "again"},
		{409, problem("idempotency-in-progress"), "again"},
		{408, "", "again"}, {425, "", "again"}, {429, "", "again"}, {500, "", "again"}, {503, problem("service-unavailable"), "again"},
		{400, "", "failed"}, {401, problem("unauthenticated"), "again"}, {404, "", "failed"}, {409, problem("invalid-transition"), "failed"},
		{410, problem("user-erased"), "failed"}, {422, problem("idempotency-key-reuse"), "failed"}, {302, "", "failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/forum/api/v1/internal/notes" {
				t.Errorf("%d: the redirect was followed to %s %s", c.status, r.Method, r.URL.Path)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		}))
		save, err := RejectionNote{URL: srv.URL, Token: "secret"}.Do(t.Context(), rejectionJob())
		srv.Close()
		got := "again"
		var p *web.Error
		switch {
		case errors.As(err, &p) && p.Kind.Status < 500:
			got = "failed"
		case err == nil:
			result, warnings, _ := save(context.Background(), nil)
			b, _ := json.Marshal([]any{result, warnings})
			got = string(b)
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%d %s: %s, %v, want %s", c.status, c.body, got, err, c.want)
		}
	}
}

// Every try sends the same, or the forum would refuse the second one.
func TestRejectionNoteRepeats(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Header.Get("Idempotency-Key")+" "+r.Header.Get("Authorization")+" "+string(b))
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	for attempt := range 2 {
		job := rejectionJob()
		job.Attempt = attempt + 1
		if _, err := (RejectionNote{URL: srv.URL, Token: "secret"}).Do(t.Context(), job); err == nil {
			t.Fatal("503 was taken for success")
		}
	}
	want := `00000000-0000-4000-8000-000000000003 Bearer secret {"audience":["00000000-0000-4000-8000-000000000004"],` +
		`"author":"00000000-0000-4000-8000-000000000002","body":"Run abc-001 (Jan) was sent back to draft.\n\nReason: Week 3",` +
		`"run":"00000000-0000-4000-8000-000000000001","title":"Run rejected: abc-001"}`
	if len(sent) != 2 || sent[0] != want || sent[1] != want {
		t.Errorf("sent %q, want twice %q", sent, want)
	}

	// Without a forum the Job ends, so that they do not pile up.
	save, err := RejectionNote{}.Do(t.Context(), rejectionJob())
	if err != nil {
		t.Fatal(err)
	}
	if _, warnings, _ := save(t.Context(), nil); len(warnings) != 1 {
		t.Errorf("warnings = %v", warnings)
	}
}
