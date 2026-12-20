package identity

import (
	"math/rand/v2"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Display names (commons docs/data-model.md, User, note 5):
//   - a friendly default made when the User row is made: an adjective and
//     the first given name, with matching initials where possible
//     ("Maverick Manoj");
//   - the name comes from given_name, else the first word of name that is
//     not an initial; the surname is not used;
//   - with no usable name in Latin script: an adjective and an animal
//     ("Curious Koel");
//   - 1 to 64 characters, at least one letter in any script; longer is cut.

// Kind words, hand-picked. At least one per common initial.
var adjectives = []string{
	"Amazing", "Bright", "Brave", "Cheerful", "Curious", "Calm", "Daring", "Diligent",
	"Eager", "Earnest", "Fearless", "Friendly", "Gentle", "Genial", "Happy", "Helpful",
	"Inventive", "Inspired", "Jolly", "Joyful", "Keen", "Kind", "Lively", "Lucky",
	"Mindful", "Maverick", "Nimble", "Noble", "Optimistic", "Open", "Patient", "Plucky",
	"Quick", "Quiet", "Radiant", "Resolute", "Sunny", "Steady", "Thoughtful", "Tireless",
	"Upbeat", "Unstoppable", "Valiant", "Vivid", "Wise", "Warm", "Xenial", "Youthful",
	"Zealous", "Zesty",
}

// Animals of the Indian subcontinent.
var animals = []string{
	"Koel", "Tiger", "Peacock", "Elephant", "Mongoose", "Myna", "Bulbul", "Langur",
	"Hornbill", "Kingfisher", "Leopard", "Dolphin", "Otter", "Pangolin", "Sparrow",
	"Gaur", "Nilgai", "Cheetal", "Lion", "Squirrel",
}

// MaxDisplayName is the longest display name, in characters _(assumed)_.
const MaxDisplayName = 64

// ValidDisplayName applies the rule the database also checks: 1 to 64
// characters, at least one letter.
func ValidDisplayName(s string) bool {
	n := utf8.RuneCountInString(s)
	if n < 1 || n > MaxDisplayName || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func isLatinWord(w string) bool {
	if w == "" {
		return false
	}
	for _, r := range w {
		if !unicode.Is(unicode.Latin, r) && r != '-' && r != '\'' {
			return false
		}
	}
	return true
}

// firstName picks the usable first name: given_name, else the first word of
// name that is not an initial. "" if there is none in Latin script.
func firstName(givenName, name string) string {
	for _, src := range []string{givenName, name} {
		for _, w := range strings.Fields(src) {
			w = strings.TrimRight(w, ".,")
			if utf8.RuneCountInString(w) < 2 {
				continue // an initial such as "R." or "K"
			}
			if !isLatinWord(w) {
				break // not Latin script: try the next source
			}
			r, size := utf8.DecodeRuneInString(w)
			return string(unicode.ToUpper(r)) + strings.ToLower(w[size:])
		}
	}
	return ""
}

func cut(s string) string {
	if utf8.RuneCountInString(s) <= MaxDisplayName {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:MaxDisplayName]))
}

// SuggestDisplayName makes one friendly name.
func SuggestDisplayName(givenName, name string, rnd *rand.Rand) string {
	if rnd == nil {
		rnd = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	first := firstName(givenName, name)
	if first == "" {
		return adjectives[rnd.IntN(len(adjectives))] + " " + animals[rnd.IntN(len(animals))]
	}
	initial := strings.ToUpper(first[:1])
	var matching []string
	for _, a := range adjectives {
		if a[:1] == initial {
			matching = append(matching, a)
		}
	}
	pool := matching
	if len(pool) == 0 {
		pool = adjectives
	}
	return cut(pool[rnd.IntN(len(pool))] + " " + first)
}

// SuggestDisplayNames makes up to n distinct names, for the on-boarding
// shuffle (GET /users/me/display-name-suggestions).
func SuggestDisplayNames(givenName, name string, n int) []string {
	rnd := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	seen := map[string]bool{}
	var out []string
	for tries := 0; len(out) < n && tries < n*10; tries++ {
		s := SuggestDisplayName(givenName, name, rnd)
		// Mix in animal names too, so the shuffle has variety.
		if tries%3 == 2 {
			s = SuggestDisplayName("", "", rnd)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
