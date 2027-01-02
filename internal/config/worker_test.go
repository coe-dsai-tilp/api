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

func TestLoadWorkerStore(t *testing.T) {
	for _, c := range []struct {
		uploads, content, key, clamd string
		ok, copies, builds           bool
	}{
		{"", "", "", "", true, false, false},
		{"up", "", "k", "", true, false, false},
		{"up", "pub", "k", "", true, true, false},
		{"up", "pub", "k", "tcp://127.0.0.1:3310", true, true, true},
		{"up", "pub", "", "", false, false, false},
		{"", "pub", "k", "tcp://127.0.0.1:3310", false, false, false},
		{"up", "", "k", "tcp://127.0.0.1:3310", false, false, false},
		// The content bucket is open to the public in part, and an upload is not checked.
		{"same", "same", "k", "", false, false, false},
	} {
		t.Setenv("DATABASE_URL", "postgres://localhost/x")
		t.Setenv("WORKER_INTERVAL", "")
		t.Setenv("S3_UPLOADS_BUCKET", c.uploads)
		t.Setenv("S3_CONTENT_BUCKET", c.content)
		t.Setenv("S3_ACCESS_KEY", c.key)
		t.Setenv("S3_SECRET_KEY", c.key)
		t.Setenv("CLAMD_ADDRESS", c.clamd)
		got, err := LoadWorker()
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
		if err == nil && (got.PublicCopies() != c.copies || got.Builds() != c.builds) {
			t.Errorf("%+v: copies %v, builds %v", c, got.PublicCopies(), got.Builds())
		}
	}
}
