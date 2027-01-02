package forum

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

var downloadNames = []string{
	"notes.txt", "my notes (1).txt", "a+b & c=d%20.txt", `quote".txt`, `back\slash.txt`, "line\nbreak.txt",
	"नोट्स ११.pdf", "naïve café.txt", "日本.png", "😀.txt", "semi;colon,comma.txt", "'single'.txt",
}

// S3 signs a space as %20. url.Values writes it as +, and the store refuses the link.
func TestPresignGetWritesSpacesAsS3Does(t *testing.T) {
	s := NewS3AttachmentStore("https://s3.test", "r", "b", "a", "s")
	for _, name := range downloadNames {
		link, _, err := s.PresignGet(t.Context(), "forum/1", name, "text/plain", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(u.RawQuery, "+") {
			t.Errorf("%q: a + in %s", name, u.RawQuery)
		}
		checkDisposition(t, name, u.Query().Get("response-content-disposition"))
	}
}

// A browser reads the name from this header. Other than ASCII has to be encoded in it,
// as headers cannot hold it.
func checkDisposition(t *testing.T, name, header string) {
	t.Helper()
	for _, r := range header {
		if r < ' ' || r > '~' {
			t.Errorf("%q: %q in the header %q", name, r, header)
		}
	}
	kind, params, err := mime.ParseMediaType(header)
	if want := sanitizeFilename(name); err != nil || kind != "attachment" || params["filename"] != want {
		t.Errorf("%q: %q, %v, want the name %q", name, header, err, want)
	}
}

// The links against a store that checks signatures. Runs when TEST_S3_ENDPOINT,
// TEST_S3_BUCKET, TEST_S3_ACCESS_KEY and TEST_S3_SECRET_KEY are set.
func TestRealStoreLinks(t *testing.T) {
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("TEST_S3_ENDPOINT is not set")
	}
	region := os.Getenv("TEST_S3_REGION")
	if region == "" {
		region = "us-east-1"
	}
	s := NewS3AttachmentStore(endpoint, region, os.Getenv("TEST_S3_BUCKET"), os.Getenv("TEST_S3_ACCESS_KEY"), os.Getenv("TEST_S3_SECRET_KEY"))
	id, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	key, body := "forum-test/"+id, []byte("hello")
	do := func(method, link string, body []byte, headers map[string]string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, link, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res, string(b)
	}
	link, _, headers, err := s.PresignPut(t.Context(), key, "text/plain", int64(len(body)), "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if res, b := do("PUT", link, body, headers); res.StatusCode != 200 {
		t.Fatalf("upload: %d %s", res.StatusCode, b)
	}
	t.Cleanup(func() {
		if err := s.DeleteObject(context.Background(), key); err != nil {
			t.Error(err)
		}
	})
	for _, name := range downloadNames {
		link, _, err := s.PresignGet(t.Context(), key, name, "text/plain", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		res, b := do("GET", link, nil, nil)
		if res.StatusCode != 200 || b != string(body) || res.Header.Get("Content-Type") != "text/plain" {
			t.Errorf("%q: %d %.200s", name, res.StatusCode, b)
			continue
		}
		checkDisposition(t, name, res.Header.Get("Content-Disposition"))
	}
}
