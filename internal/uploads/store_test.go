package uploads

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeleteObjectUsesSignedS3Delete(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodDelete {
			t.Errorf("method = %q, want DELETE", r.Method)
		}
		if r.URL.Path != "/test-bucket/uploads/object-1" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("missing SigV4 Authorization header")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	s := NewS3(srv.URL, "us-east-1", "test-bucket", "access", "secret")
	if err := s.DeleteObject(t.Context(), "uploads/object-1"); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("S3 DELETE request was not sent")
	}
}

func TestDeleteObjectReturnsS3Errors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "denied", http.StatusForbidden) }))
	defer srv.Close()
	s := NewS3(srv.URL, "us-east-1", "test-bucket", "access", "secret")
	if err := s.DeleteObject(t.Context(), "uploads/object-1"); err == nil {
		t.Fatal("expected S3 error")
	}
}
