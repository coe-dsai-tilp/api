package uploads

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	pause = time.Millisecond
	os.Exit(m.Run())
}

func TestEscapeKey(t *testing.T) {
	if got := EscapeKey("a b/c+d&e=f@g%h#i?j/अ~_-.x"); got != "a%20b/c%2Bd%26e%3Df%40g%25h%23i%3Fj/%E0%A4%85~_-.x" {
		t.Errorf("got %s", got)
	}
}

// A store that fails for a moment is asked again, and one that refuses is not.
func TestAgain(t *testing.T) {
	for status, want := range map[int]int{500: 3, 503: 3, 429: 3, 403: 1, 404: 1} {
		n := 0
		s := stubS3(t, func(w http.ResponseWriter, _ *http.Request) {
			if n++; n < 3 {
				w.WriteHeader(status)
			}
		})
		err := s.Put(t.Context(), "k", 0, shaHex(nil), Meta{}, func() (io.ReadCloser, error) { return http.NoBody, nil })
		if n != want || (err == nil) != (want == 3) {
			t.Errorf("%d: %d calls, %v", status, n, err)
		}
	}
}

// S3 can say 200 and mean no.
func TestFailureInTheBody(t *testing.T) {
	s := stubS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
	})
	if err := s.Copy(t.Context(), "a", "b", Meta{}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Errorf("Copy: %v", err)
	}
	if _, err := s.List(t.Context(), "a"); err == nil {
		t.Error("List: no error")
	}
	if err := s.Delete(t.Context(), []string{"a"}); err == nil {
		t.Error("Delete: no error")
	}
	// Names that XML cannot hold go one by one, after the others, and no fault is hidden.
	var calls []string
	status := http.StatusNoContent
	s = stubS3(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		if r.Method == "POST" {
			_, _ = io.WriteString(w, `<DeleteResult/>`)
			return
		}
		w.WriteHeader(status)
	})
	keys := []string{"a\ufffe", "good", "\uffff.html", "a\x01", "a\xff", "tab\t"}
	if err := s.Delete(t.Context(), keys); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if got, want := strings.Join(calls, ", "), "POST /b/, DELETE /b/a%EF%BF%BE, DELETE /b/%EF%BF%BF.html, DELETE /b/a%01, DELETE /b/a%FF"; got != want {
		t.Errorf("calls: %s, want %s", got, want)
	}
	if keys[0] != "a\ufffe" || keys[5] != "tab\t" {
		t.Errorf("the keys of the caller have changed: %q", keys)
	}
	status = http.StatusForbidden
	if err := s.Delete(t.Context(), keys); err == nil {
		t.Error("Delete: a refusal is not told")
	}
	s = stubS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<DeleteResult><Error><Key>a</Key><Code>AccessDenied</Code></Error></DeleteResult>`)
	})
	if err := s.Delete(t.Context(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Errorf("Delete: %v", err)
	}
}

// RealS3 needs a store that checks signatures, with a bucket for tests:
// TEST_S3_ENDPOINT, TEST_S3_BUCKET, TEST_S3_ACCESS_KEY, TEST_S3_SECRET_KEY.
func TestRealS3(t *testing.T) {
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("TEST_S3_ENDPOINT is not set")
	}
	ctx := t.Context()
	s := NewS3(endpoint, "us-east-1", os.Getenv("TEST_S3_BUCKET"), os.Getenv("TEST_S3_ACCESS_KEY"), os.Getenv("TEST_S3_SECRET_KEY"))
	put := func(key string, body []byte) error {
		sum := sha256.Sum256(body)
		return s.Put(ctx, key, int64(len(body)), hex.EncodeToString(sum[:]), Meta{ContentType: "text/html; charset=utf-8"}, func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil })
	}
	names := []string{"plain.html", "a b.html", "c++.html", "a&b=c.pdf", "100%.txt", "%41.txt", "q?x#y.txt", "me@x,y;z'(1)!*$.txt", "हिन्दी/पाठ १.html", "x<y>\".txt", "\ufffd\U0001fffe.txt", "a\ufffe.txt", "a\uffff.txt"}
	large := bytes.Repeat([]byte("0123456789abcdef"), chunk/16+10) // more than one part
	for i, n := range names {
		if err := put("t/"+n, []byte(fmt.Sprintf("body %x", i))); err != nil {
			t.Fatalf("Put %q: %v", n, err)
		}
		if err := s.Copy(ctx, "t/"+n, "copy/"+n, Meta{ContentType: "text/plain", CacheControl: "max-age=1"}); err != nil {
			t.Fatalf("Copy %q: %v", n, err)
		}
		var got bytes.Buffer
		if err := s.Read(ctx, "copy/"+n, 6, &got); err != nil || got.String() != fmt.Sprintf("body %x", i) {
			t.Fatalf("Read %q: %q, %v", n, got.String(), err)
		}
	}
	r, err := s.request(ctx, "HEAD", "copy/c++.html", "", nil, nil)
	if err != nil || r.Header.Get("Content-Type") != "text/plain" || r.Header.Get("Cache-Control") != "max-age=1" {
		t.Errorf("the copy has %v, %v", r, err)
	}
	if err := put("t/large", large); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := s.Read(ctx, "t/large", int64(len(large)), &got); err != nil || !bytes.Equal(got.Bytes(), large) {
		t.Errorf("the large one: %d bytes, %v", got.Len(), err)
	}
	if err := put("t/empty", nil); err != nil {
		t.Errorf("an empty one: %v", err)
	}
	if err := s.Put(ctx, "t/wrong", 1, shaHex([]byte("b")), Meta{}, func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("a")), nil }); err == nil {
		t.Error("a body with another SHA-256 was taken")
	}
	if err := s.Read(ctx, "t/none", 5, io.Discard); !errors.Is(err, ErrNotFound) {
		t.Errorf("one that is not there: %v", err)
	}
	wrong := *s
	wrong.Bucket += "-missing"
	if err := wrong.Read(ctx, "t/none", 5, io.Discard); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a bucket that is not there: %v", err)
	}
	list, err := s.List(ctx, "t/")
	if err != nil || len(list) != len(names)+2 {
		t.Fatalf("List: %v, %v", list, err)
	}
	keys := []string{"t/none"}
	found := map[string]int64{}
	for _, o := range list {
		found[o.Key] = o.Size
		keys = append(keys, o.Key)
	}
	for _, n := range names {
		if found["t/"+n] != 6 {
			t.Errorf("List has no %q of 6 bytes", n)
		}
	}
	if found["t/large"] != int64(len(large)) {
		t.Errorf("List: the large one has %d bytes", found["t/large"])
	}
	// More than one page, and more than one call to delete.
	for i := range 1005 {
		if err := put(fmt.Sprintf("many/%04d", i), []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	many, err := s.List(ctx, "many/")
	if err != nil || len(many) != 1005 {
		t.Fatalf("List: %d, %v", len(many), err)
	}
	for _, o := range many {
		keys = append(keys, o.Key)
	}
	if err := s.Delete(ctx, keys); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"t/", "many/"} {
		if left, err := s.List(ctx, prefix); err != nil || len(left) != 0 {
			t.Errorf("left: %v, %v", left, err)
		}
	}
	if left, err := s.List(ctx, "copy/"); err != nil || len(left) != len(names) {
		t.Errorf("left: %v, %v", left, err)
	}
	for _, n := range names {
		_ = s.Delete(ctx, []string{"copy/" + n})
	}
}
