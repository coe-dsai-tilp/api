package forumworker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/forum"
)

type mockDB struct {
	items        []OutboxItem
	targets      map[string]ThreadTargets
	sent         []string
	failed       map[string]int
	lastErr      map[string]string
	cleanupCalls int
}

func (m *mockDB) ClaimOutbox(_ context.Context, _, maxAttempts int, _ time.Duration) ([]OutboxItem, error) {
	var out []OutboxItem
	for _, it := range m.items {
		if it.Attempts < maxAttempts {
			out = append(out, it)
		}
	}
	return out, nil
}

func (m *mockDB) GetThreadTargets(_ context.Context, id string) (ThreadTargets, error) {
	t, ok := m.targets[id]
	if !ok {
		return ThreadTargets{}, errors.New("missing")
	}
	return t, nil
}

func (m *mockDB) MarkSent(_ context.Context, id string) error {
	m.sent = append(m.sent, id)
	return nil
}

func (m *mockDB) MarkFailed(_ context.Context, id string, attempts int, _ time.Time, errText string) error {
	if m.failed == nil {
		m.failed = map[string]int{}
	}
	if m.lastErr == nil {
		m.lastErr = map[string]string{}
	}
	m.failed[id] = attempts
	m.lastErr[id] = errText
	return nil
}

func (m *mockDB) CleanupExpired(context.Context) (int, error) {
	m.cleanupCalls++
	return 1, nil
}

type mockCore struct {
	calls []struct{ key, user, ref string }
	err   error
}

func (m *mockCore) SendNotice(_ context.Context, key, user, ref string) (forum.Notice, error) {
	m.calls = append(m.calls, struct{ key, user, ref string }{key, user, ref})
	if m.err != nil {
		return forum.Notice{}, m.err
	}
	return forum.Notice{ID: "n1", Kind: "forum"}, nil
}

type mockStorage struct {
	deleted []string
	err     error
}

func (m *mockStorage) DeleteObject(_ context.Context, key string) error {
	if m.err != nil {
		return m.err
	}
	m.deleted = append(m.deleted, key)
	return nil
}

func TestRecipientsAndIdempotencyKeys(t *testing.T) {
	assignee := "44444444-4444-4444-8444-444444444444"
	targets := ThreadTargets{
		Ref:          "DIS-2026-000001",
		AuthorID:     "11111111-1111-4111-8111-111111111111",
		Participants: []string{"22222222-2222-4222-8222-222222222222"},
		AssigneeID:   &assignee,
	}
	// Reply excludes the reply author ("by").
	r := RecipientsFor("thread.reply", json.RawMessage(`{"by":"11111111-1111-4111-8111-111111111111"}`), targets)
	if len(r) != 2 {
		t.Fatalf("expected 2 recipients excluding reply author, got %v", r)
	}
	// Assigned notifies only assignee.
	r = RecipientsFor("thread.assigned", json.RawMessage(`{"to":"33333333-3333-4333-8333-333333333333"}`), targets)
	if len(r) != 1 || r[0] != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("unexpected assigned recipients: %v", r)
	}
	// Deterministic per-recipient idempotency key.
	k1 := RecipientIdempotencyKey("55555555-5555-4555-8555-555555555555", targets.AuthorID)
	k2 := RecipientIdempotencyKey("55555555-5555-4555-8555-555555555555", targets.AuthorID)
	k3 := RecipientIdempotencyKey("55555555-5555-4555-8555-555555555555", targets.Participants[0])
	if k1 != k2 || k1 == k3 {
		t.Fatalf("keys must be deterministic and unique per recipient: %s %s %s", k1, k2, k3)
	}
}

func TestBackoff(t *testing.T) {
	if got := Backoff(1, 5*time.Second, time.Minute); got != 5*time.Second {
		t.Fatalf("attempt 1: %v", got)
	}
	if got := Backoff(3, 5*time.Second, time.Minute); got != 20*time.Second {
		t.Fatalf("attempt 3: %v", got)
	}
	if got := Backoff(20, 5*time.Second, time.Minute); got != time.Minute {
		t.Fatalf("attempt 20 cap: %v", got)
	}
}

func TestWorkerProcessesNoticesPurgesAndRetries(t *testing.T) {
	tid := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	db := &mockDB{
		items: []OutboxItem{
			{ID: "o1", Kind: "thread.reply", ThreadID: &tid, Payload: json.RawMessage(`{"by":"11111111-1111-4111-8111-111111111111"}`), IdempotencyKey: "66666666-6666-4666-8666-666666666666"},
			{ID: "o2", Kind: "attachment.purge", Payload: json.RawMessage(`{"storage_key":"forum/t1/a1"}`), IdempotencyKey: "77777777-7777-4777-8777-777777777777"},
		},
		targets: map[string]ThreadTargets{
			tid: {
				Ref:          "DIS-2026-000001",
				AuthorID:     "11111111-1111-4111-8111-111111111111",
				Participants: []string{"22222222-2222-4222-8222-222222222222"},
			},
		},
	}
	core := &mockCore{}
	storage := &mockStorage{}
	w := &Worker{DB: db, Core: core, Storage: storage, Cfg: DefaultConfig()}

	n, err := w.ProcessOnce(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("expected 2 processed, got n=%d err=%v", n, err)
	}
	if len(core.calls) != 1 || core.calls[0].user != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("unexpected core calls: %+v", core.calls)
	}
	if len(storage.deleted) != 1 || storage.deleted[0] != "forum/t1/a1" {
		t.Fatalf("unexpected deleted keys: %v", storage.deleted)
	}
	if len(db.sent) != 2 {
		t.Fatalf("expected 2 sent, got %v", db.sent)
	}

	// Outage triggers retry scheduling instead of marking sent.
	db.sent = nil
	core.err = forum.ErrCoreUnavailable
	if _, err := w.ProcessOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if db.failed["o1"] != 1 {
		t.Fatalf("expected attempt 1 recorded on o1, got %v", db.failed)
	}
}
