package config

import (
	"testing"
	"time"
)

func TestLoadWorker(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("WORKER_INTERVAL", "")
	if _, err := LoadWorker(); err == nil {
		t.Fatal("no DATABASE_URL was accepted")
	}
	t.Setenv("DATABASE_URL", "postgres://localhost/x")
	for in, want := range map[string]time.Duration{
		"": time.Minute, "1s": time.Second, "90s": 90 * time.Second, "1h": time.Hour,
		"0s": 0, "-1m": 0, "2h": 0, "60": 0, "often": 0, // 0: refused
	} {
		t.Setenv("WORKER_INTERVAL", in)
		c, err := LoadWorker()
		if want == 0 && err == nil {
			t.Errorf("WORKER_INTERVAL=%q was accepted", in)
		}
		if want != 0 && (err != nil || c.Interval != want) {
			t.Errorf("WORKER_INTERVAL=%q: %v, %v, want %v", in, c.Interval, err, want)
		}
	}
}
