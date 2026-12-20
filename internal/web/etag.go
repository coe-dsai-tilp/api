package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ETag makes a strong ETag from a resource's id and its updated_at. Every
// write to a row moves updated_at (a trigger sets it), so the tag changes
// whenever the stored resource changes (api.md section 1, Concurrency).
func ETag(id string, updatedAt time.Time) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", id, updatedAt.UnixNano())))
	return `"` + hex.EncodeToString(h[:12]) + `"`
}

// CheckIfMatch enforces If-Match on PATCH and PUT of a mutable resource:
// missing is 428 precondition-required, stale is 412 precondition-failed.
// Weak tags never match, because the comparison is strong (RFC 9110).
func CheckIfMatch(r *http.Request, current string) error {
	h := strings.TrimSpace(r.Header.Get("If-Match"))
	if h == "" {
		return Problem(PreconditionRequired, "Send If-Match with the ETag from your last read.")
	}
	if h == "*" {
		return nil
	}
	for _, tag := range strings.Split(h, ",") {
		if strings.TrimSpace(tag) == current {
			return nil
		}
	}
	return Problem(PreconditionFailed, "The resource changed since you read it. Read it again and retry.")
}
