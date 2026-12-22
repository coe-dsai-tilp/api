package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCourseSearchRateLimit(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), RequestIDMiddleware, ClientIPMiddleware(""))
	h = CourseSearchRateLimit(1)(h)

	for i, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/courses/search", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("request %d status = %d, want %d", i+1, rec.Code, want)
		}
		if i == 1 && rec.Header().Get("Retry-After") == "" {
			t.Fatal("429 response has no Retry-After")
		}
	}
}
