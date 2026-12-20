package identity

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestFirstName(t *testing.T) {
	cases := map[[2]string]string{
		{"Manoj", "Manoj Kumar"}:   "Manoj",
		{"", "R. Asha Rao"}:        "Asha",
		{"", "K Suresh"}:           "Suresh",
		{"", "आशा राव"}:            "",
		{"आशा", "Asha Rao"}:        "Asha",
		{"", ""}:                   "",
		{"aSHA", ""}:               "Asha",
	}
	for in, want := range cases {
		if got := firstName(in[0], in[1]); got != want {
			t.Errorf("firstName(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestSuggestDisplayName(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		s := SuggestDisplayName("Manoj", "Manoj Kumar", rnd)
		if !strings.HasPrefix(s, "M") || !strings.HasSuffix(s, " Manoj") {
			t.Fatalf("got %q, want an M adjective and Manoj", s)
		}
		if !ValidDisplayName(s) {
			t.Fatalf("invalid name %q", s)
		}
	}
	s := SuggestDisplayName("", "आशा राव", rnd)
	parts := strings.Fields(s)
	if len(parts) != 2 || strings.Contains(s, "राव") {
		t.Fatalf("non-Latin name gave %q, want adjective and animal", s)
	}
	long := strings.Repeat("a", 100)
	if got := SuggestDisplayName(long, "", rnd); len([]rune(got)) > MaxDisplayName {
		t.Fatalf("not cut: %d characters", len([]rune(got)))
	}
}

func TestValidDisplayName(t *testing.T) {
	for s, want := range map[string]bool{
		"Alpha123":              true,
		"123":                   false,
		"":                      false,
		"आशा":                   true,
		" Asha":                 false,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false,
	} {
		if got := ValidDisplayName(s); got != want {
			t.Errorf("ValidDisplayName(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestSuggestDisplayNamesDistinct(t *testing.T) {
	got := SuggestDisplayNames("Asha", "Asha Rao", 5)
	if len(got) != 5 {
		t.Fatalf("got %d names", len(got))
	}
	seen := map[string]bool{}
	for _, s := range got {
		if seen[s] {
			t.Fatalf("duplicate %q in %v", s, got)
		}
		seen[s] = true
	}
}
