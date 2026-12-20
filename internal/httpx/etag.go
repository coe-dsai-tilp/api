package httpx

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
)

// StrongETag makes a strong ETag from the exact response bytes.
func StrongETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// RequireIfMatch checks If-Match for a PATCH or PUT on a mutable resource
// (api.md section 1, Concurrency). A missing header is 428, a stale one is
// 412. It writes the problem and returns false when the call must stop.
func RequireIfMatch(w http.ResponseWriter, r *http.Request, current string) bool {
	h := strings.TrimSpace(r.Header.Get("If-Match"))
	if h == "" {
		WriteProblem(w, r, PreconditionRequired, "The If-Match header is required.", nil)
		return false
	}
	if h == "*" {
		return true
	}
	for _, candidate := range strings.Split(h, ",") {
		if strings.TrimSpace(candidate) == current {
			return true
		}
	}
	WriteProblem(w, r, PreconditionFailed, "The resource has changed. Read it again and retry.", nil)
	return false
}
