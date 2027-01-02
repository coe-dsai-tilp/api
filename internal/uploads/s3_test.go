package uploads

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func stubS3(t *testing.T, h http.HandlerFunc) *S3 {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewS3(srv.URL, "r", "b", "a", "s")
}

func TestCompleteReadsTheBody(t *testing.T) {
	for body, ok := range map[string]bool{
		`<CompleteMultipartUploadResult/>`:          true,
		`<Error><Code>InternalError</Code></Error>`: false,
		``: false,
	} {
		s := stubS3(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
		if err := s.Complete(context.Background(), "k", "u", nil); (err == nil) != ok {
			t.Errorf("Complete with %q: %v", body, err)
		}
	}
}

func TestListPartsReadsEveryPage(t *testing.T) {
	s := stubS3(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("part-number-marker") == "" {
			_, _ = io.WriteString(w, `<R><Part><PartNumber>1</PartNumber></Part><IsTruncated>true</IsTruncated><NextPartNumberMarker>1</NextPartNumberMarker></R>`)
			return
		}
		_, _ = io.WriteString(w, `<R><Part><PartNumber>2</PartNumber></Part><IsTruncated>false</IsTruncated></R>`)
	})
	parts, err := s.ListParts(context.Background(), "k", "u")
	if err != nil || len(parts) != 2 || parts[1].Number != 2 {
		t.Fatalf("ListParts = %v, %v", parts, err)
	}
}
