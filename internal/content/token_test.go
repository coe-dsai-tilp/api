package content

import (
	"strings"
	"testing"
	"time"
)

func TestStartToken(t *testing.T) {
	s := Signer{Secret: []byte("0123456789abcdef0123456789abcdef"), BaseURL: "https://content.example/"}
	now := time.Now()
	url, exp := s.StartURL(Start{User: "u", Run: "r", RevNo: 3, ItemID: "i"}, now)
	if !strings.HasPrefix(url, "https://content.example/g/start?t=") || exp.Sub(now) != StartTTL {
		t.Fatalf("url %q exp %v", url, exp)
	}
	tok := strings.TrimPrefix(url, "https://content.example/g/start?t=")
	st, err := s.Verify(tok, now)
	if err != nil || st.User != "u" || st.RevNo != 3 {
		t.Fatalf("verify: %v %+v", err, st)
	}
	if _, err := s.Verify(tok, now.Add(time.Minute)); err == nil {
		t.Error("expired token accepted")
	}
	other := Signer{Secret: []byte("another-secret-another-secret-xx")}
	if _, err := other.Verify(tok, now); err == nil {
		t.Error("token with another secret accepted")
	}
	if _, err := s.Verify(tok[:len(tok)-2]+"AA", now); err == nil {
		t.Error("tampered token accepted")
	}
}

func TestCleanPath(t *testing.T) {
	for in, want := range map[string]string{
		"fig1.png": "fig1.png", "js/app.js": "js/app.js", "": "", "/etc/passwd": "",
		"../x": "", "a/../b": "", "a/./b": "", `a\b`: "", "a//b": "",
	} {
		if got := cleanPath(in); got != want {
			t.Errorf("cleanPath(%q) = %q, want %q", in, got, want)
		}
	}
}
