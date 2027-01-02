package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/bundle"
	"github.com/coe-dsai-tilp/api/internal/publish"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// These tests need pgdb's 20270102090000_public_copy. They upload courses, run the real
// worker on them, and read them as people do. The files are in memory, or in a store that
// checks signatures if TEST_S3_ENDPOINT is set (see internal/uploads/objects_test.go).

type bucket interface {
	publish.Store
	publish.Source
}

// memory is a store for tests.
type memory struct {
	sync.Mutex
	files map[string][]byte
}

func (m *memory) Put(_ context.Context, key string, size int64, sum string, _ uploads.Meta, open uploads.Opener) error {
	f, err := open()
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != sum || int64(len(b)) != size {
		return errors.New("the body is another than announced")
	}
	m.Lock()
	defer m.Unlock()
	m.files[key] = b
	return nil
}

func (m *memory) Copy(_ context.Context, from, to string, _ uploads.Meta) error {
	m.Lock()
	defer m.Unlock()
	b, ok := m.files[from]
	if !ok {
		return uploads.ErrNotFound
	}
	m.files[to] = b
	return nil
}

func (m *memory) List(_ context.Context, prefix string) ([]uploads.Object, error) {
	m.Lock()
	defer m.Unlock()
	var out []uploads.Object
	for k, b := range m.files {
		if strings.HasPrefix(k, prefix) {
			out = append(out, uploads.Object{Key: k, Size: int64(len(b))})
		}
	}
	return out, nil
}

func (m *memory) Delete(_ context.Context, keys []string) error {
	m.Lock()
	defer m.Unlock()
	for _, k := range keys {
		delete(m.files, k)
	}
	return nil
}

func (m *memory) Read(_ context.Context, key string, _ int64, w io.Writer) error {
	m.Lock()
	defer m.Unlock()
	b, ok := m.files[key]
	if !ok {
		return uploads.ErrNotFound
	}
	_, err := w.Write(b)
	return err
}

// hooked calls copying before each copy.
type hooked struct {
	bucket
	copying func()
	broken  error // what Copy returns
}

func (h *hooked) Copy(ctx context.Context, from, to string, meta uploads.Meta) error {
	if h.copying != nil {
		h.copying()
	}
	if h.broken != nil {
		return h.broken
	}
	return h.bucket.Copy(ctx, from, to, meta)
}

// scanner finds malware in files with the word virus. meanwhile runs once in each scan of a
// course.
type scanner struct{ meanwhile func() }

func (s *scanner) Ready(context.Context) error { return nil }
func (s *scanner) File(_ context.Context, r io.Reader) (string, error) {
	if f := s.meanwhile; f != nil {
		s.meanwhile = nil
		f()
	}
	b, err := io.ReadAll(r)
	if bytes.Contains(b, []byte("virus")) {
		return "Test-Virus", err
	}
	return "", err
}

type publishEnv struct {
	*env
	builder           publish.Builder
	builds, rebuilds  worker.Queue
	store             *hooked
	scanner           *scanner
	run, id           string // the short form, and the uuid
	author, moderator string
	admin             string
	n                 int
}

// setupPublish makes a draft Run with an author, and a worker.
func setupPublish(t *testing.T) *publishEnv {
	e := setup(t)
	slug, _, _, draft := e.fixtures()
	courseID, orgID := e.courseIDs(slug)
	p := &publishEnv{env: e, scanner: &scanner{}, run: draft, author: e.user("author"), moderator: e.user("mod"), admin: e.user("admin")}
	p.id = e.scalar(`SELECT id::text FROM run WHERE course_id = $1 AND code = '003'`, courseID)
	e.grant(e.onboard(p.author), "author", "course", courseID)
	e.grant(e.onboard(p.moderator), "course_moderator", "course", courseID)
	e.grant(e.onboard(p.admin), "org_admin", "org", orgID)
	p.store = &hooked{bucket: &memory{files: map[string][]byte{}}}
	if endpoint := os.Getenv("TEST_S3_ENDPOINT"); endpoint != "" {
		p.store.bucket = uploads.NewS3(endpoint, "us-east-1", os.Getenv("TEST_S3_BUCKET"), os.Getenv("TEST_S3_ACCESS_KEY"), os.Getenv("TEST_S3_SECRET_KEY"))
	}
	// What other tests left would use their files, which are not here.
	e.exec(`UPDATE job SET status = 'failed', finished_at = now(), problem = '{"title": "left"}'
		WHERE kind IN ('revision.build', 'run.rebuild_public', 'run.purge') AND status IN ('queued', 'processing')`)
	pool, log := e.workerPool(), slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	p.builder = publish.Builder{Pool: pool, Log: log, Uploads: p.store, Store: p.store, Scanner: p.scanner, Limits: bundle.DefaultLimits, Dir: t.TempDir()}
	copies := publish.PublicCopy{Pool: pool, Store: p.store}
	p.builds = worker.Queue{Pool: pool, Log: log, Poll: 10 * time.Millisecond, Handlers: map[string]worker.Handler{"revision.build": p.builder.Handle}}
	p.rebuilds = worker.Queue{Pool: pool, Log: log, Poll: 10 * time.Millisecond, Handlers: map[string]worker.Handler{"run.rebuild_public": copies.Handle, "run.purge": copies.Handle}}
	return p
}

type file struct{ name, body string }

// upload puts a ZIP into the store, as the upload calls do, and asks for a build. It
// returns the Job.
func (p *publishEnv) upload(manifest string, files ...file) string {
	p.t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, f := range append([]file{{"manifest.json", manifest}}, files...) {
		out, err := w.Create(f.name)
		if err != nil {
			p.t.Fatal(err)
		}
		_, _ = io.WriteString(out, f.body)
	}
	if err := w.Close(); err != nil {
		p.t.Fatal(err)
	}
	h := sha256.Sum256(buf.Bytes())
	sum := hex.EncodeToString(h[:])
	p.n++
	key := fmt.Sprintf("uploads/%s/%d", p.id, p.n)
	if err := p.store.Put(p.t.Context(), key, int64(buf.Len()), sum, uploads.Meta{}, func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil }); err != nil {
		p.t.Fatal(err)
	}
	id := p.scalar(`INSERT INTO upload (created_by, run_id, s3_key, s3_upload_id, size_bytes, sha256, part_size, parts_total, status, expires_at)
		VALUES ($1, $2, $3, 'x', $4, $5, 8388608, 1, 'complete', now() + interval '1 day') RETURNING id::text`, p.userID(p.author), p.id, key, buf.Len(), sum)
	r := p.do("POST", "/runs/"+p.run+"/revisions", p.author, "application/json", fmt.Sprintf(`{"kind": "bundle", "upload_id": %q, "note": "Nr %d"}`, id, p.n))
	p.expect(r, 202, "")
	return r.body["id"].(string)
}

// drain runs the queue until it has no Job of this Run left.
func (p *publishEnv) drain(q worker.Queue) {
	p.t.Helper()
	var kinds []string
	for k := range q.Handlers {
		kinds = append(kinds, k)
	}
	ctx, stop := context.WithCancel(p.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); q.Run(ctx) }()
	defer func() { stop(); <-done }()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if left := p.scalar(`SELECT count(*)::text FROM job WHERE run_id = $1 AND kind = ANY ($2) AND (status = 'queued' OR status = 'processing' AND created_by IS NOT NULL)`, p.id, kinds); left == "0" {
			return
		}
	}
	p.t.Fatal("the jobs did not end")
}

func (p *publishEnv) build(job, want string) {
	p.t.Helper()
	p.drain(p.builds)
	p.want("job", p.scalar(`SELECT status || ' ' || attempts FROM job WHERE id = $1`, job), want)
}

// work runs the Job, and then every Job that it asked for. It returns the Job as the author
// sees it.
func (p *publishEnv) work(job, want string) map[string]any {
	p.t.Helper()
	p.build(job, want)
	p.copies()
	r := p.do("GET", "/jobs/"+job, p.author, "", "")
	p.expect(r, 200, "")
	return r.body
}

// copies runs the Jobs about public files.
func (p *publishEnv) copies() {
	p.t.Helper()
	p.drain(p.rebuilds)
	p.want("failed", p.scalar(`SELECT count(*)::text FROM job WHERE run_id = $1 AND kind LIKE 'run.%' AND status = 'failed'`, p.id), "0")
}

// files has the names below a folder of the Run, without the folder of the build.
func (p *publishEnv) files(root string) string {
	p.t.Helper()
	all, err := p.store.List(p.t.Context(), root+p.id+"/")
	if err != nil {
		p.t.Fatal(err)
	}
	var names []string
	for _, o := range all {
		_, name, _ := strings.Cut(o.Key[len(root+p.id+"/"):], "/")
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func (p *publishEnv) want(what, got, want string) {
	p.t.Helper()
	if got != want {
		p.t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

// outline is what someone sees: title, how it is read, and the address of public ones,
// which must lead to a file.
func (p *publishEnv) outline(token string) string {
	p.t.Helper()
	r := p.do("GET", "/runs/"+p.run+"/items", token, "", "")
	if r.status != 200 {
		return fmt.Sprint(r.status)
	}
	var out []string
	for _, i := range r.body["items"].([]any) {
		it := i.(map[string]any)
		read := it["read"].(map[string]any)
		out = append(out, fmt.Sprintf("%s:%s", it["title"], read["via"]))
		if read["via"] == "public" {
			u, err := url.Parse(read["href"].(string))
			if err != nil {
				p.t.Fatal(err)
			}
			key := strings.TrimPrefix(u.Path, "/")
			if l, err := p.store.List(p.t.Context(), key); err != nil || !slices.ContainsFunc(l, func(o uploads.Object) bool { return o.Key == key }) {
				p.t.Fatalf("%s leads to %q, which is not there (%v)", it["title"], key, err)
			}
		}
	}
	return strings.Join(out, " ")
}

func (p *publishEnv) patch(body string) {
	p.t.Helper()
	r := p.do("GET", "/runs/"+p.run, p.author, "", "")
	p.expect(r, 200, "")
	p.expect(p.do("PATCH", "/runs/"+p.run, p.author, mergePatch, body, "If-Match", r.header.Get("ETag")), 200, "")
}

func (p *publishEnv) approve() {
	p.t.Helper()
	p.patch(fmt.Sprintf(`{"starts_at": %q, "ends_at": %q, "enrol_opens_at": %q, "enrol_closes_at": %q}`,
		ts(-time.Hour), ts(90*24*time.Hour), ts(-48*time.Hour), ts(24*time.Hour)))
	r := p.do("POST", "/runs/"+p.run+"/approve", p.moderator, "", "")
	p.expect(r, 200, "")
	if r.body["job"] == nil {
		p.t.Fatalf("approve started no job: %s", r.raw)
	}
}

func (p *publishEnv) revisions() string {
	return p.scalar(`SELECT jsonb_array_length(revisions) || '/' || coalesce(current_rev, 0) FROM run WHERE id = $1`, p.id)
}

const course = `{"version": 1, "items": [
  {"path": "intro/", "title": "Welcome", "kind": "page", "flags": {"teaser": true}},
  {"path": "पाठ 1 & c++ 100%.pdf", "title": "Strange", "kind": "pdf", "starts_at": "2027-01-11T09:00:00+05:30"},
  {"path": "sample.html", "title": "Sample", "kind": "page", "flags": {"preview": true}},
  {"path": "draft.html", "title": "Hidden", "kind": "page", "flags": {"hidden": true}}]}`

var courseFiles = []file{{"intro/index.html", "<p>Hi"}, {"intro/a.css", "p{}"}, {"पाठ 1 & c++ 100%.pdf", "%PDF"}, {"sample.html", "s"}, {"draft.html", "d"}}

const allFiles = "draft.html intro/a.css intro/index.html sample.html पाठ 1 & c++ 100%.pdf"

// The way of a course from the upload to the learners, and back.
func TestPublishCourse(t *testing.T) {
	p := setupPublish(t)
	job := p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.want("result", fmt.Sprint(job["result"].(map[string]any)["rev_no"], len(job["result"].(map[string]any)["items"].([]any)), job["warnings"]), "1 4 []")
	p.want("revisions", p.revisions(), "1/1")
	p.want("files", p.files("runs/"), allFiles)
	p.want("nobody can see a draft", p.files("public/runs/"), "")
	p.want("schedule", p.scalar(`SELECT revisions -> 0 ->> 'schedule' FROM run WHERE id = $1`, p.id),
		`{"`+p.run+`-01": {"ends_at": null, "starts_at": "2027-01-11T09:00:00+05:30"}}`)

	p.approve()
	p.copies()
	p.want("teasers", p.files("public/runs/"), "intro/a.css intro/index.html")
	p.want("closed", p.outline(""), "Welcome:public Strange:none Sample:none")

	p.patch(`{"access_mode": "preview", "access_audience": "all"}`)
	p.copies()
	p.want("preview", p.files("public/runs/"), "intro/a.css intro/index.html sample.html")
	p.patch(`{"access_mode": "open"}`)
	p.copies()
	p.want("open", p.files("public/runs/"), "intro/a.css intro/index.html sample.html पाठ 1 & c++ 100%.pdf")
	p.want("open", p.outline(""), "Welcome:public Strange:public Sample:public")

	// A new version of an open Run is public at once, also before its rebuild has run.
	id := p.upload(course, append([]file{{"intro/b.css", "b"}}, courseFiles...)...)
	p.build(id, "succeeded 1")
	p.want("new version", p.outline(""), "Welcome:public Strange:public Sample:public")
	p.copies()
	p.want("only the new one", p.files("public/runs/"), "intro/a.css intro/b.css intro/index.html sample.html पाठ 1 & c++ 100%.pdf")
	p.want("old private files stay", p.files("runs/"), "draft.html draft.html intro/a.css intro/a.css intro/b.css intro/index.html intro/index.html sample.html sample.html पाठ 1 & c++ 100%.pdf पाठ 1 & c++ 100%.pdf")

	// New dates make a revision with the same files.
	r := p.do("POST", "/runs/"+p.run+"/revisions", p.author, "application/json", fmt.Sprintf(`{"kind": "schedule", "schedule": {"%s-02": {"starts_at": %q, "ends_at": null}}}`, p.run, ts(time.Hour)))
	p.expect(r, 201, "")
	p.want("new dates", p.outline(""), "Welcome:public Strange:public Sample:public")

	p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.want("taken down", p.files("public/runs/"), "")
	p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.want("restored", p.outline(""), "Welcome:public Strange:public Sample:public")

	// A takedown and a restore that are worked on in the wrong order.
	p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.exec(`UPDATE job SET created_at = now() + interval '1 second' WHERE run_id = $1 AND kind = 'run.purge' AND status = 'queued'`, p.id)
	p.copies()
	p.want("restored in the end", p.outline(""), "Welcome:public Strange:public Sample:public")

	p.patch(`{"access_mode": "closed", "access_audience": null}`)
	p.copies()
	p.want("closed again", p.files("public/runs/"), "intro/a.css intro/b.css intro/index.html")
}

// What the worker cannot publish leaves no files and no revision, and the author is told.
func TestRefusedCourse(t *testing.T) {
	p := setupPublish(t)
	one := func(path string) string {
		return fmt.Sprintf(`{"version": 1, "items": [{"path": %q, "title": "T", "kind": "page"}]}`, path)
	}
	for what, c := range map[string]struct {
		id   string
		want string
	}{
		"malware":       {p.upload(one("a.html"), file{"a.html", "a virus"}), "malware was found (Test-Virus)"},
		"no manifest":   {p.upload("", file{"a.html", "a"}), "cannot be read"},
		"no index.html": {p.upload(one("w/"), file{"w/a.html", "a"}), "has no index.html"},
	} {
		job := p.work(c.id, "failed 1")
		if s := fmt.Sprint(job["problem"]); !strings.Contains(s, c.want) {
			t.Errorf("%s: %s", what, s)
		}
		if n := p.scalar(`SELECT string_agg(text, '') FROM notice WHERE user_id = $1 AND text LIKE '%' || $2 || '%'`, p.userID(p.author), c.id); !strings.Contains(n, c.want) {
			t.Errorf("%s: the notice says %q", what, n)
		}
	}
	id := p.upload(one("a.html"), file{"a.html", "a"})
	p.exec(`UPDATE upload SET sha256 = repeat('0', 64) WHERE id = (SELECT upload_id FROM job WHERE id = $1)`, id)
	if s := fmt.Sprint(p.work(id, "failed 1")["problem"]); !strings.Contains(s, "SHA-256") {
		t.Errorf("damaged: %s", s)
	}
	id = p.upload(one("a.html"), file{"a.html", "a"})
	if err := p.store.Delete(t.Context(), []string{fmt.Sprintf("uploads/%s/%d", p.id, p.n)}); err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprint(p.work(id, "failed 1")["problem"]); !strings.Contains(s, "no longer there") {
		t.Errorf("gone: %s", s)
	}
	// It was sent before one that is published already.
	p.work(p.upload(one("a.html"), file{"a.html", "a"}), "succeeded 1")
	id = p.upload(one("a.html"), file{"a.html", "old"})
	p.exec(`UPDATE job SET created_at = now() - interval '1 hour' WHERE id = $1`, id)
	if s := fmt.Sprint(p.work(id, "failed 1")["problem"]); !strings.Contains(s, "sent later is published already") {
		t.Errorf("older: %s", s)
	}
	r := p.do("POST", "/runs/"+p.run+"/revisions", p.author, "application/json", `{"kind": "forge", "source_commit": "`+strings.Repeat("a", 40)+`"}`)
	p.expect(r, 202, "")
	if s := fmt.Sprint(p.work(r.body["id"].(string), "failed 1")["problem"]); !strings.Contains(s, "Upload the course as a ZIP") {
		t.Errorf("forge: %s", s)
	}
	p.want("revisions", p.revisions(), "1/1")
	p.want("files", p.files("runs/")+p.files("public/runs/"), "a.html")
}

// A second upload: ids, dates from two places, renames, and lessons that learners used.
func TestNextVersion(t *testing.T) {
	p := setupPublish(t)
	item := func(path, title, more string) string {
		return fmt.Sprintf(`{"path": %q, "title": %q, "kind": "page"%s}`, path, title, more)
	}
	manifest := func(top string, items ...string) string {
		return `{"version": 1, ` + top + `"items": [` + strings.Join(items, ", ") + `]}`
	}
	schedule := func() string {
		return p.scalar(`SELECT string_agg(right(key, 2) || ' ' || coalesce(left(value ->> 'starts_at', 10), 'none'), ', ' ORDER BY key)
			FROM run, jsonb_each(revisions -> -1 -> 'schedule') WHERE id = $1`, p.id)
	}
	at := func(day int) string { return fmt.Sprintf(`, "starts_at": "2027-03-%02dT09:00:00+05:30"`, day) }
	files := []file{{"a.html", "a"}, {"b.html", "b"}, {"c.html", "c"}}
	p.work(p.upload(manifest("", item("a.html", "A", at(1)), item("b.html", "B", at(2)), item("c.html", "C", at(3))), files...), "succeeded 1")
	p.want("dates of the manifest", schedule(), "00 2027-03-01, 01 2027-03-02, 02 2027-03-03")

	// B gets a date in the UI, and C loses its date there.
	p.expect(p.do("POST", "/runs/"+p.run+"/revisions", p.author, "application/json",
		fmt.Sprintf(`{"kind": "schedule", "schedule": {"%[1]s-01": {"starts_at": "2027-04-02T09:00:00+05:30", "ends_at": null}, "%[1]s-02": {"starts_at": null, "ends_at": null}}}`, p.run)), 201, "")
	p.want("dates of the UI", schedule(), "00 2027-03-01, 01 2027-04-02, 02 none")

	// All three get other dates in the next upload. Only A has no date of the UI.
	job := p.work(p.upload(manifest(`"was_in": 2, `, item("a.html", "A", at(11)), item("z.html", "B", at(12)+`, "was": "b.html"`), item("c.html", "C", at(13))),
		file{"a.html", "a"}, file{"z.html", "b"}, file{"c.html", "c"}), "succeeded 1")
	p.want("both", schedule(), "00 2027-03-11, 01 2027-04-02, 02 none")
	warnings, _ := json.Marshal(job["warnings"])
	if s := string(warnings); strings.Count(s, "were not used") != 2 || !strings.Contains(s, `\"B\"`) || !strings.Contains(s, `\"C\"`) {
		t.Errorf("warnings: %s", s)
	}
	where, _ := json.Marshal(job["result"])
	if s := string(where); !strings.Contains(s, `"rev_no":3`) || !strings.Contains(s, `{"change":"moved","item_id":"`+p.run+`-01","path":"z.html","title":"B"}`) {
		t.Errorf("result: %s", s)
	}
	// Once more: the dates of the UI still count, also two uploads later.
	job = p.work(p.upload(manifest("", item("a.html", "A", ""), item("z.html", "B", ""), item("c.html", "C", "")),
		file{"a.html", "a"}, file{"z.html", "b"}, file{"c.html", "c"}), "succeeded 1")
	p.want("two uploads later", schedule(), "01 2027-04-02, 02 none")
	p.want("warnings", fmt.Sprint(job["warnings"]), "[]")

	// A learner has used B, so it cannot go. C can.
	p.approve()
	learner := p.user("learner")
	p.onboard(learner)
	r := p.do("POST", "/runs/"+p.run+"/enrolments", learner, "", "")
	p.expect(r, 201, "")
	p.exec(`INSERT INTO progress (enrolment_id, item_id, state) VALUES ($1, $2, 'done')`, r.body["id"], p.run+"-01")
	before := p.files("runs/")
	job = p.work(p.upload(manifest("", item("a.html", "A", "")), file{"a.html", "a"}), "failed 1")
	if s := fmt.Sprint(job["problem"]); !strings.Contains(s, "item-ids-in-use") || !strings.Contains(s, `"B" (`+p.run+`-01)`) || !strings.Contains(s, "item_ids:["+p.run+"-01]") {
		t.Errorf("in use: %s", s)
	}
	p.want("no files of the refused one", p.files("runs/"), before)
	job = p.work(p.upload(manifest("", item("a.html", "A", ""), item("z.html", "B", "")), file{"a.html", "a"}, file{"z.html", "b"}), "succeeded 1")
	if s := fmt.Sprint(job["warnings"]); !strings.Contains(s, `"C" (`+p.run+`-02) is no longer`) {
		t.Errorf("gone: %s", s)
	}
}

// A learner opens lessons that are not public, as the content host serves them: with the
// key from the auth call, which must name a stored file.
func TestReadPublishedCourse(t *testing.T) {
	p := setupPublish(t)
	files := []file{{"week/index.html", "w"}, {"week/bild ä.png", "b"}, {"पाठ 1 & c++ 100%.pdf", "%PDF"}, {"later.html", "l"}}
	p.work(p.upload(`{"version": 1, "items": [{"path": "week/", "title": "Week", "kind": "page"}, {"path": "पाठ 1 & c++ 100%.pdf", "title": "Hindi", "kind": "pdf"},
		 {"path": "later.html", "title": "Later", "kind": "page", "starts_at": "2099-01-11T09:00:00+05:30"}]}`, files...), "succeeded 1")
	p.approve()
	p.copies()
	p.want("nothing is public", p.files("public/runs/"), "")
	learner := p.user("learner")
	id := p.onboard(learner)
	p.expect(p.do("POST", "/runs/"+p.run+"/enrolments", learner, "", ""), 201, "")
	p.want("outline", p.outline(learner), "Week:gated Hindi:gated Later:none")
	open := func(href string) string {
		t.Helper()
		u, err := url.Parse(href)
		if err != nil {
			t.Fatal(err)
		}
		st, err := testSigner.Verify(u.Query().Get("t"), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r := p.doInternal("GET", fmt.Sprintf("/internal/gated-auth?run=%s&rev=%d&path=%s", st.Run, st.RevNo, url.QueryEscape(st.Path)), contentToken, "", "", "X-Commons-User", id)
		p.expect(r, 200, "")
		header := r.header.Get("X-Commons-S3-Key")
		if strings.ContainsFunc(header, func(c rune) bool { return c <= ' ' || c > '~' }) {
			t.Errorf("the header is not plain: %q", header)
		}
		key, err := url.PathUnescape(header)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		for _, f := range files {
			if strings.HasSuffix(key, "/"+f.name) {
				if err := p.store.Read(t.Context(), key, int64(len(f.body)), &b); err != nil {
					t.Fatalf("%s: %v", key, err)
				}
			}
		}
		return b.String()
	}
	for n, want := range []string{"w", "%PDF"} {
		r := p.do("GET", fmt.Sprintf("/runs/%[1]s/items/%[1]s-%02[2]d", p.run, n), learner, "", "", "Accept", "application/json")
		p.expect(r, 200, "")
		p.want("lesson", open(r.body["read"].(map[string]any)["href"].(string)), want)
	}
	r := p.do("GET", "/runs/"+p.run+"/items/"+p.run+"-00/files?path="+url.QueryEscape("bild ä.png"), learner, "", "", "Accept", "application/json")
	p.expect(r, 200, "")
	p.want("a picture of the lesson", open(r.body["url"].(string)), "b")
	p.expect(p.do("GET", "/runs/"+p.run+"/items/"+p.run+"-02", learner, "", ""), 403, "not-yet-available")
}

// The Job is given up while the worker is at it, so the database answers no more. Then the
// worker removes what it wrote, and nothing else.
func TestLostJob(t *testing.T) {
	p := setupPublish(t)
	p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.approve()
	p.copies()
	empty := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }
	others := []string{"runs/other-" + p.tag + "/1/a.html", "public/runs/other-" + p.tag + "/1/a.html"}
	for _, key := range others {
		if err := p.store.Put(t.Context(), key, 0, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", uploads.Meta{}, empty); err != nil {
			t.Fatal(err)
		}
	}
	job := p.upload(course, courseFiles...)
	p.exec(`UPDATE job SET status = 'processing', attempts = 1, started_at = now() WHERE id = $1`, job)
	p.scanner.meanwhile = func() {
		p.exec(`UPDATE job SET status = 'failed', finished_at = now(), problem = '{"title": "Lost"}' WHERE id = $1`, job)
	}
	if _, err := p.builder.Handle(t.Context(), worker.Job{ID: job, Kind: "revision.build", RunID: &p.id, Attempt: 1}); err == nil || !strings.Contains(err.Error(), "job-not-yours") {
		t.Fatalf("err = %v", err)
	}
	p.want("files", p.files("runs/"), allFiles)
	p.want("public files", p.files("public/runs/"), "intro/a.css intro/index.html")
	for _, key := range others {
		if l, err := p.store.List(t.Context(), key); err != nil || len(l) != 1 {
			t.Errorf("%s of another run is gone (%v)", key, err)
		}
	}
}

// Without its public copy an open course is not published: its links would lead nowhere.
func TestNoPublicCopy(t *testing.T) {
	p := setupPublish(t)
	p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.approve()
	p.copies()
	job := p.upload(course, courseFiles...)
	p.exec(`UPDATE job SET status = 'processing', attempts = 1, started_at = now() WHERE id = $1`, job)
	p.store.broken = errors.New("the store is full")
	save, err := p.builder.Handle(t.Context(), worker.Job{ID: job, Kind: "revision.build", RunID: &p.id, Attempt: 1})
	if save != nil || !errors.Is(err, p.store.broken) {
		t.Fatalf("err = %v", err)
	}
	p.store.broken = nil
	p.exec(`UPDATE job SET status = 'failed', finished_at = now(), problem = '{"title": "x"}' WHERE id = $1`, job)
	p.copies()
	p.want("files", p.files("runs/"), allFiles)
	p.want("outline", p.outline(""), "Welcome:public Strange:none Sample:none")
}

// What a person did in the database must not cost the files of a course.
func TestEditedByHand(t *testing.T) {
	p := setupPublish(t)
	job := p.upload(course, courseFiles...)
	p.work(job, "succeeded 1")
	p.approve()
	p.copies()
	const public = "intro/a.css intro/index.html"
	rebuild := func() error {
		t.Helper()
		id := p.scalar(`INSERT INTO job (kind, run_id, status, attempts, started_at) VALUES ('run.rebuild_public', $1, 'processing', 1, now()) RETURNING id::text`, p.id)
		_, err := publish.PublicCopy{Pool: p.builder.Pool, Store: p.store}.Handle(t.Context(), worker.Job{ID: id, Kind: "run.rebuild_public", RunID: &p.id, Attempt: 1})
		p.exec(`UPDATE job SET status = 'succeeded', finished_at = now() WHERE id = $1`, id) // copies() wants none that failed
		return err
	}
	edit := func(prefix string) {
		t.Helper()
		p.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
			UPDATE run SET revisions = jsonb_set(revisions, '{0,s3_prefix}', '"` + prefix + `"') WHERE id = '` + p.id + `'; END $$`)
	}

	// The Job that published the course is queued again.
	p.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
		UPDATE job SET status = 'queued', started_at = NULL, finished_at = NULL, result = NULL, updated_at = now() - interval '1 hour' WHERE id = '` + job + `'; END $$`)
	if s := fmt.Sprint(p.work(job, "failed 2")["problem"]); !strings.Contains(s, "published already") {
		t.Errorf("queued again: %s", s)
	}
	p.want("files", p.files("runs/"), allFiles)
	p.want("public files", p.files("public/runs/"), public)

	// The revision names a folder that others use too.
	mine := p.scalar(`SELECT revisions -> 0 ->> 's3_prefix' FROM run WHERE id = $1`, p.id)
	for _, prefix := range []string{"runs/", "/", "runs/x/", "runs/11111111-2222-3333-4444-555555555555/1/"} {
		edit(prefix)
		if err := rebuild(); err == nil || !strings.Contains(err.Error(), "other runs") {
			t.Errorf("%q: %v", prefix, err)
		}
	}
	// Nothing of the Run is public then. Its own files go, also in a takedown, and no others.
	p.want("its own are gone", p.files("public/runs/"), "")
	other := "public/runs/11111111-2222-3333-4444-555555555555/1/" + p.tag + ".html"
	put := func(key string) {
		t.Helper()
		if err := p.store.Put(t.Context(), key, 0, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", uploads.Meta{}, func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }); err != nil {
			t.Fatal(err)
		}
	}
	put(other)
	put("public/runs/" + p.id + "/old/a.html")
	put("public/runs/" + p.id + "/old/a\uffff.html") // a name that no course can have, and that stops nothing
	p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.want("a takedown", p.files("public/runs/"), "")
	if l, err := p.store.List(t.Context(), other); err != nil || len(l) != 1 {
		t.Errorf("the file of another run is gone (%v)", err)
	}
	edit(mine)
	p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.want("there again", p.files("public/runs/"), public)

	// The private files are gone. What is public stays, unless it may not.
	all, err := p.store.List(t.Context(), mine)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range all {
		if err := p.store.Delete(t.Context(), []string{o.Key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rebuild(); err == nil || !strings.Contains(err.Error(), "no files in the store") {
		t.Errorf("no files: %v", err)
	}
	p.want("the last copy", p.files("public/runs/"), public)
	p.exec(`UPDATE run SET status = 'suspended', meta = meta || '{"suspended_from": "running"}' WHERE id = $1`, p.id)
	if err := rebuild(); err != nil {
		t.Errorf("taken down: %v", err)
	}
	p.want("taken down", p.files("public/runs/"), "")

	// A folder that was put in by hand, and that is deep enough to be of one course.
	seed := "seed/" + p.tag + "/1/"
	edit(seed)
	put("public/" + seed + "a.html")
	if err := rebuild(); err != nil {
		t.Errorf("by hand: %v", err)
	}
	if l, err := p.store.List(t.Context(), "public/"+seed); err != nil || len(l) != 0 {
		t.Errorf("by hand: %v, %v", l, err)
	}
}

// A worker was killed during the first try. The second one takes its files away.
func TestSecondTry(t *testing.T) {
	p := setupPublish(t)
	job := p.upload(course, courseFiles...)
	for _, root := range []string{"runs/", "public/runs/"} {
		if err := p.store.Put(t.Context(), root+p.id+"/"+job+"-1/left.html", 0, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", uploads.Meta{}, func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }); err != nil {
			t.Fatal(err)
		}
	}
	// The trigger on job would set updated_at to now.
	p.exec(`DO $$ BEGIN SET LOCAL session_replication_role = replica;
		UPDATE job SET attempts = 1, updated_at = now() - interval '1 hour' WHERE id = '` + job + `'; END $$`)
	p.build(job, "succeeded 2")
	p.want("files", p.files("runs/"), allFiles)
	p.want("public files", p.files("public/runs/"), "")
}

// What people do while a build is in work.
func TestMeanwhile(t *testing.T) {
	p := setupPublish(t)
	p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.approve()
	p.patch(`{"access_mode": "open", "access_audience": "all"}`)
	p.copies()

	// Taken down. The course is published, and nobody can open a file of it.
	p.scanner.meanwhile = func() {
		p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	}
	p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.want("revisions", p.revisions(), "2/2")
	p.want("taken down", p.files("public/runs/"), "")
	p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()

	// The public copy is being made when the Run is taken down, or its access is narrowed.
	// The Job for that is done before the build goes on and writes more files.
	for _, c := range []struct {
		what, want string
		do         func()
	}{
		{"taken down during the copy", "", func() {
			p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
		}},
		{"narrowed during the copy", "intro/a.css intro/index.html", func() { p.patch(`{"access_mode": "closed", "access_audience": null}`) }},
	} {
		var once sync.Once
		p.store.copying = func() { once.Do(func() { p.store.copying = nil; c.do(); p.copies() }) }
		p.build(p.upload(course, courseFiles...), "succeeded 1")
		p.store.copying = nil
		if c.want == "" && p.files("public/runs/") == "" {
			t.Errorf("%s: the build wrote no file afterwards, so this tests nothing", c.what)
		}
		p.copies()
		p.want(c.what, p.files("public/runs/"), c.want)
		if c.want == "" {
			p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
		} else {
			p.patch(`{"access_mode": "open", "access_audience": "all"}`)
		}
		p.copies()
	}

	// Someone saves new dates at the very moment of the publishing. Both are kept.
	p.scanner.meanwhile = func() {
		tx, err := p.pool.Begin(t.Context())
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := tx.Exec(t.Context(), `UPDATE run SET current_rev = 5, revisions = revisions || jsonb_build_array(revisions -> -1 ||
			jsonb_build_object('rev_no', 5, 'schedule', jsonb_build_object($2::text, jsonb_build_object('starts_at', '2027-05-05T09:00:00+05:30'))))
			WHERE id = $1`, p.id, p.run+"-02"); err != nil {
			t.Error(err)
		}
		go func() {
			// Until the build waits for this.
			for range 500 {
				var waits bool
				if err := p.pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%publish_revision%')`).Scan(&waits); err != nil || waits {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = tx.Commit(context.Background())
		}()
	}
	job := p.work(p.upload(course, courseFiles...), "succeeded 1")
	p.want("revision", fmt.Sprint(job["result"].(map[string]any)["rev_no"]), "6")
	if s := p.scalar(`SELECT revisions -> -1 ->> 'schedule' FROM run WHERE id = $1`, p.id); !strings.Contains(s, "2027-05-05") {
		t.Errorf("the new dates are lost: %s", s)
	}

	// The access is narrowed while the public copy of an open Run is made.
	p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.expect(p.do("POST", "/runs/"+p.run+"/restore", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	var once sync.Once
	p.store.copying = func() {
		once.Do(func() {
			p.exec(`UPDATE run SET access_mode = 'closed', access_audience = NULL WHERE id = $1`, p.id)
		})
	}
	p.copies()
	p.store.copying = nil
	p.want("narrowed", p.files("public/runs/"), "intro/a.css intro/index.html")

	// A rebuild leaves the files of a build that is in work, unless the Run is down.
	p.patch(`{"access_mode": "open", "access_audience": "all"}`)
	p.copies()
	build := p.scalar(`INSERT INTO job (kind, run_id, status, attempts, started_at) VALUES ('revision.build', $1, 'processing', 1, now()) RETURNING id::text`, p.id)
	for _, folder := range []string{build + "-1", build + "-2"} {
		if err := p.store.Put(t.Context(), "public/runs/"+p.id+"/"+folder+"/"+folder[37:]+".html", 0, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", uploads.Meta{}, func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }); err != nil {
			t.Fatal(err)
		}
	}
	p.exec(`INSERT INTO job (kind, run_id, created_by) VALUES ('run.rebuild_public', $1, $2)`, p.id, p.userID(p.author))
	p.copies()
	p.want("the one in work stays", p.files("public/runs/"), "1.html intro/a.css intro/index.html sample.html पाठ 1 & c++ 100%.pdf")
	p.expect(p.do("POST", "/runs/"+p.run+"/suspend", p.admin, "application/json", `{"reason": "test"}`), 200, "")
	p.copies()
	p.want("but not after a takedown", p.files("public/runs/"), "")
	p.exec(`UPDATE job SET status = 'failed', finished_at = now(), problem = '{"title": "x"}' WHERE id = $1`, build)
}
