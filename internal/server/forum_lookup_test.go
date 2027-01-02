package server

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

// The forum's service token gets display names only (api-internal.md
// section 4); another service is refused.
func TestForumLookup(t *testing.T) {
	e := setup(t)
	a, b := e.user("asha"), e.user("ravi")
	e.onboardMemberC(a)
	e.onboardMemberC(b)
	ida, idb := e.userID(a), e.userID(b)
	unknown := "00000000-0000-4000-8000-000000000000"
	body := fmt.Sprintf(`{"ids": [%q, %q, %q]}`, ida, idb, unknown)

	r := e.do("POST", "/users/lookup", forumToken, "application/json", body)
	e.expect(r, 200, "")
	got := map[string]bool{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		if _, ok := m["name"]; ok || m["display_name"] == "" {
			t.Fatalf("item: %v", m)
		}
		got[m["id"].(string)] = true
	}
	if len(got) != 2 || !got[ida] || !got[idb] {
		t.Fatalf("lookup: %s", r.raw)
	}

	var raw []byte
	if err := e.pool.QueryRow(context.Background(), `SELECT detail FROM audit_event
		WHERE action = 'user.read' AND actor_user_id IS NULL AND detail -> 'ids' ? $1`, ida).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var detail map[string]any
	if err := json.Unmarshal(raw, &detail); err != nil || detail["service"] != "forum" || len(detail["ids"].([]any)) != 2 {
		t.Fatalf("detail: %s", raw)
	}

	e.expect(e.do("POST", "/users/lookup", contentToken, "application/json", body), 403, "forbidden")
	e.expect(e.do("POST", "/users/lookup", "not-a-token", "application/json", body), 401, "unauthenticated")
	e.expect(e.do("POST", "/users/lookup", forumToken, "application/json", `{"ids": []}`), 422, "validation")
	// Only the lookup takes a service token here.
	e.expect(e.do("POST", "/users/search", forumToken, "application/json", `{"email": "x@example.org"}`), 401, "unauthenticated")
}
