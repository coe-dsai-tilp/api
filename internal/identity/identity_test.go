package identity

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestDefaultDisplayName(t *testing.T) {
	cases := []struct {
		name     string
		claims   Claims
		wantWord string // the second word, when known
	}{
		{"given_name wins", Claims{Subject: "s1", GivenName: "Manoj", Name: "Manoj Kumar"}, "Manoj"},
		{"first word that is not an initial", Claims{Subject: "s2", Name: "A. Priya Nair"}, "Priya"},
		{"non-Latin name falls back to an animal", Claims{Subject: "s3", Name: "आशा राव"}, ""},
		{"no name at all", Claims{Subject: "s4"}, ""},
	}
	for _, c := range cases {
		got := DefaultDisplayName(&c.claims)
		words := strings.Fields(got)
		if len(words) != 2 {
			t.Errorf("%s: %q should be two words", c.name, got)
			continue
		}
		if c.wantWord != "" && words[1] != c.wantWord {
			t.Errorf("%s: got %q, want second word %q", c.name, got, c.wantWord)
		}
		if !hasLetter(got) || len([]rune(got)) > 64 {
			t.Errorf("%s: %q breaks the display_name rule", c.name, got)
		}
	}
}

func TestDisplayNameIsCutAt64(t *testing.T) {
	got := DefaultDisplayName(&Claims{Subject: "s", GivenName: strings.Repeat("a", 100)})
	if n := len([]rune(got)); n != 64 {
		t.Fatalf("length %d, want 64", n)
	}
}

func hasLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func TestMemStoreCreateIsStable(t *testing.T) {
	s := NewMemStore(7 * 24 * time.Hour)
	ctx := context.Background()
	if _, err := s.BySubject(ctx, "x"); err != ErrNotFound {
		t.Fatalf("got %v", err)
	}
	a, err := s.Create(ctx, &Claims{Subject: "x", Email: "x@example.ac.in"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create(ctx, &Claims{Subject: "x", Email: "x@example.ac.in"})
	if err != nil || a.ID != b.ID {
		t.Fatalf("a second Create must return the same User: %v %v", err, b)
	}
	if a.Status != Active || a.OnboardingFinished() || !a.Onboarding.EndsAt.After(time.Now()) {
		t.Errorf("unexpected new User: %+v", a)
	}
}
