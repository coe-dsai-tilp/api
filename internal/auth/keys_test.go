package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hang makes the broker of ti stop answering until the returned function is
// called, and counts the calls it gets.
func (ti *testIssuer) hang(t *testing.T, limit time.Duration) (answer func(), hits *atomic.Int32) {
	t.Helper()
	real, gate := ti.srv.Config.Handler, make(chan struct{})
	hits = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-gate:
			real.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	ti.oidc.JWKSURL, ti.oidc.Client = srv.URL, &http.Client{Timeout: limit}
	return sync.OnceFunc(func() { close(gate) }), hits
}

func within(t *testing.T, limit time.Duration, what string, f func()) {
	t.Helper()
	start := time.Now()
	f()
	if d := time.Since(start); d > limit {
		t.Fatalf("%s took %v, want at most %v", what, d, limit)
	}
}

// Requests wait for a broker that hangs together, not one behind the other.
func TestBrokerHangs(t *testing.T) {
	ti := newIssuer(t)
	answer, hits := ti.hang(t, 500*time.Millisecond)
	tok := ti.sign(ti.header(), ti.claims())
	within(t, 2*time.Second, "10 requests at once", func() {
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if _, err := ti.oidc.Verify(context.Background(), tok); err == nil || errors.Is(err, ErrInvalidToken) {
					t.Errorf("err = %v, want one about the keys", err)
				}
			})
		}
		wg.Wait()
	})
	// Just after a failure nobody waits again.
	within(t, 250*time.Millisecond, "a request after the failure", func() {
		if _, err := ti.oidc.Verify(context.Background(), tok); err == nil {
			t.Error("no error without keys")
		}
	})
	if n := hits.Load(); n != 1 {
		t.Fatalf("fetches = %d, want 1", n)
	}
	// Then it is tried again.
	answer()
	ti.clock = ti.clock.Add(retryFetch)
	if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
}

// A token with an unknown key id starts a fetch. Tokens with a known key do
// not wait for it, and still work when the key set is old and the fetch fails.
func TestKnownKeysWhileTheBrokerHangs(t *testing.T) {
	ti := newIssuer(t)
	tok := ti.sign(ti.header(), ti.claims())
	if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	_, hits := ti.hang(t, 500*time.Millisecond)
	ti.clock = ti.clock.Add(minRefetch)
	h := ti.header()
	h["kid"] = "unknown"
	unknown := ti.sign(h, ti.claims())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ti.oidc.Verify(context.Background(), unknown)
	}()
	for hits.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	within(t, 250*time.Millisecond, "a known key", func() {
		if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
			t.Error(err)
		}
	})
	<-done
	ti.settle()
	ti.clock = ti.clock.Add(keyTTL)
	tok = ti.sign(ti.header(), ti.claims())
	within(t, 250*time.Millisecond, "a known key of an old set", func() {
		if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
			t.Error(err)
		}
	})
	ti.settle()
	if n := hits.Load(); n != 2 {
		t.Fatalf("fetches = %d, want 2", n)
	}
}

// settle waits until no fetch runs.
func (ti *testIssuer) settle() {
	for {
		ti.oidc.mu.Lock()
		fetching := ti.oidc.fetching
		ti.oidc.mu.Unlock()
		if fetching == nil {
			return
		}
		<-fetching
	}
}

// A key that the broker took away counts until the refresh is done, not longer.
func TestRemovedKeyIsRefusedAfterTheRefresh(t *testing.T) {
	ti := newIssuer(t)
	old := ti.header()
	if _, err := ti.oidc.Verify(context.Background(), ti.sign(old, ti.claims())); err != nil {
		t.Fatal(err)
	}
	ti.kid, ti.clock = "k2", ti.clock.Add(keyTTL)
	tok := ti.sign(old, ti.claims())
	if _, err := ti.oidc.Verify(context.Background(), tok); err != nil {
		t.Fatalf("during the refresh: %v", err)
	}
	ti.settle()
	if _, err := ti.oidc.Verify(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("after the refresh: %v, want an invalid token", err)
	}
}

// The request that started the fetch may go away. The others still get the keys.
func TestFetchOutlivesItsRequest(t *testing.T) {
	ti := newIssuer(t)
	answer, hits := ti.hang(t, 5*time.Second)
	tok := ti.sign(ti.header(), ti.claims())
	ctx, leave := context.WithCancel(context.Background())
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { _, err := ti.oidc.Verify(ctx, tok); first <- err }()
	for hits.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	go func() { _, err := ti.oidc.Verify(context.Background(), tok); second <- err }()
	leave()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first = %v, want canceled", err)
	}
	answer()
	if err := <-second; err != nil {
		t.Fatalf("second = %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("fetches = %d, want 1", n)
	}
}
