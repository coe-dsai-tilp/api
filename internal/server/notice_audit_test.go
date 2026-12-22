package server

import (
	"fmt"
	"testing"
)

// The forum's Notice writes one AuditEvent: action notice.create, object the
// User told, no actor. A replay writes no second one.
func TestForumNoticeAudited(t *testing.T) {
	e := setup(t)
	auditor, learner := e.user("auditor"), e.user("learner")
	e.onboardMemberC(auditor)
	e.onboardMemberC(learner)
	e.grantRole(auditor, "log_auditor", "")
	uid := e.userID(learner)

	key := "0b1c2d3e-4f50-4a6b-8c7d-" + e.tag + "ccdd"
	body := fmt.Sprintf(`{"user": %q, "kind": "forum", "ref": "thread-1"}`, uid)
	var id any
	for range 2 {
		r := e.doInternal("POST", "/internal/notices", forumToken, "application/json", body, "Idempotency-Key", key)
		e.expect(r, 201, "")
		id = r.body["id"]
	}

	r := e.do("POST", "/audit-events/search", auditor, "application/json",
		fmt.Sprintf(`{"filter": {"action": "notice.create", "object_type": "user", "object_id": %q}}`, uid))
	e.expect(r, 200, "")
	items := r.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("events = %d, want 1: %s", len(items), r.raw)
	}
	ev := items[0].(map[string]any)
	detail := ev["detail"].(map[string]any)
	if ev["actor"] != nil || detail["notice"] != id || detail["ref"] != "thread-1" || detail["service"] != "forum" {
		t.Fatalf("event: %s", r.raw)
	}
}
