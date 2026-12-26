package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestEvery(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	calls := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		Every(ctx, log, "test", time.Millisecond, time.Millisecond, func(tctx context.Context) error {
			calls++
			switch calls {
			case 1:
				return errors.New("the database is away")
			case 2:
				<-tctx.Done() // a call that hangs is ended
				return tctx.Err()
			}
			stop()
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3: after an error, after a timeout, and none after the end", calls)
	}
}

// The first call does not wait for the interval.
func TestEveryStartsAtOnce(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	called := false
	Every(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), "test", time.Hour, time.Second, func(context.Context) error {
		called = true
		stop()
		return nil
	})
	if !called || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("the task did not run at once")
	}
}
