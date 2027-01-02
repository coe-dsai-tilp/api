package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// fakeS3 keeps uploads of one part, and answers like S3: a multipart upload is
// gone once it is completed or aborted.
type fakeS3 struct {
	mu    sync.Mutex
	open  map[string]string // by path
	files map[string]string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path, q := r.URL.Path, r.URL.Query()
	b, _ := io.ReadAll(r.Body)
	part, isOpen := f.open[path]
	if q.Has("uploadId") && !isOpen {
		http.Error(w, `<Error><Code>NoSuchUpload</Code></Error>`, http.StatusNotFound)
		return
	}
	switch {
	case q.Has("uploads"):
		f.open[path] = ""
		_, _ = io.WriteString(w, `<R><UploadId>u</UploadId></R>`)
	case r.Method == "PUT":
		f.open[path] = string(b)
		w.Header().Set("ETag", `"e"`)
	case r.Method == "GET" && q.Has("uploadId"):
		if part == "" {
			_, _ = io.WriteString(w, `<R></R>`)
			return
		}
		_, _ = fmt.Fprintf(w, `<R><Part><PartNumber>1</PartNumber><ETag>e</ETag><Size>%d</Size></Part></R>`, len(part))
	case r.Method == "POST":
		f.files[path] = part
		delete(f.open, path)
		_, _ = io.WriteString(w, `<CompleteMultipartUploadResult/>`)
	case r.Method == "DELETE" && q.Has("uploadId"):
		delete(f.open, path)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "DELETE":
		delete(f.files, path)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "HEAD":
		file, ok := f.files[path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(file)))
	}
}

// The store can finish an upload while the API does not get to write that
// down. The upload is then open, and its parts are gone.
func TestUploadCompletedInTheStoreOnly(t *testing.T) {
	e := setup(t)
	s3 := &fakeS3{open: map[string]string{}, files: map[string]string{}}
	stub := httptest.NewServer(s3)
	t.Cleanup(stub.Close)
	pool := e.pool
	if u := os.Getenv("TEST_APP_DATABASE_URL"); u != "" { // as in setup
		var err error
		if pool, err = db.Open(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
	}
	srv := httptest.NewServer(New(Deps{Pool: pool, Verifier: auth.Multi{Dev: true}, Pager: web.NewPager([]byte("test-secret")),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), UploadStore: uploads.NewS3(stub.URL, "r", "b", "a", "s")}))
	t.Cleanup(srv.Close)
	e.srv = srv
	slug, run, _, _ := e.fixtures()
	courseID, _ := e.courseIDs(slug)
	author := e.user("uploader")
	e.grant(e.onboard(author), "author", "course", courseID)

	const file = "the lessons"
	sum := sha256.Sum256([]byte(file))
	// begin makes an upload with its part sent.
	begin := func() string {
		t.Helper()
		r := e.do("POST", "/runs/"+run+"/uploads", author, "application/json",
			fmt.Sprintf(`{"size_bytes": %d, "sha256": %q}`, len(file), hex.EncodeToString(sum[:])))
		e.expect(r, 201, "")
		id := r.body["id"].(string)
		e.expect(e.do("PUT", "/uploads/"+id+"/parts/1", author, "application/octet-stream", file,
			"Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":"), 204, "")
		return id
	}
	// lose puts the store in the state after a completion that the API lost.
	lose := func(id, file string) {
		s3.mu.Lock()
		defer s3.mu.Unlock()
		delete(s3.open, "/b/uploads/"+id)
		if file != "" {
			s3.files["/b/uploads/"+id] = file
		}
	}
	events := func(id string) string {
		return e.scalar(`SELECT count(*)::text FROM audit_event WHERE object_id = $1 AND action = 'upload.complete'`, id)
	}

	id := begin()
	e.expect(e.do("POST", "/uploads/"+id+"/complete", author, "", ""), 200, "")

	id = begin()
	lose(id, file)
	r := e.do("GET", "/uploads/"+id, author, "", "")
	e.expect(r, 200, "")
	if !strings.Contains(r.raw, `"parts_received":[1]`) {
		t.Fatalf("parts: %s", r.raw)
	}
	for range 2 {
		r = e.do("POST", "/uploads/"+id+"/complete", author, "", "")
		e.expect(r, 200, "")
		if r.body["status"] != "complete" {
			t.Fatalf("complete: %s", r.raw)
		}
	}
	if n := events(id); n != "1" {
		t.Fatalf("events = %s, want 1", n)
	}

	// Not if there is no object, or another one.
	for _, other := range []string{"", "something else"} {
		id = begin()
		lose(id, other)
		e.expect(e.do("POST", "/uploads/"+id+"/complete", author, "", ""), 500, "internal")
		if s := e.scalar(`SELECT status FROM upload WHERE id = $1`, id); s != "open" {
			t.Fatalf("status = %s, want open", s)
		}
	}

	// A build takes the upload while it is being deleted. The file stays.
	id = begin()
	e.expect(e.do("POST", "/uploads/"+id+"/complete", author, "", ""), 200, "")
	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var pid int
	if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM upload WHERE id = $1 FOR UPDATE`, id).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO job (kind, run_id, upload_id) SELECT 'revision.build', run_id, id FROM upload WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan resp, 1)
	go func() { deleted <- e.do("DELETE", "/uploads/"+id, author, "", "") }()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if e.scalar(`SELECT count(*)::text FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) != "0" {
			break
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.expect(<-deleted, 409, "upload-unusable")
	s3.mu.Lock()
	_, kept := s3.files["/b/uploads/"+id]
	s3.mu.Unlock()
	if !kept {
		t.Fatal("the file of a job is gone")
	}

	// It can be deleted too, with its object.
	id = begin()
	lose(id, file)
	e.expect(e.do("DELETE", "/uploads/"+id, author, "", ""), 204, "")
	s3.mu.Lock()
	defer s3.mu.Unlock()
	if _, ok := s3.files["/b/uploads/"+id]; ok {
		t.Fatal("the object is still there")
	}
}
