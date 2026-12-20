package identity

import (
	"context"
	"crypto/rand"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// MemStore is an in-memory Store for the scaffold, tests and demos.
type MemStore struct {
	mu     sync.Mutex
	bySub  map[string]*User
	window time.Duration
	now    func() time.Time
}

// NewMemStore makes a store. window is the on-boarding window
// (the onboarding_window setting, 7 days in the docs' example).
func NewMemStore(window time.Duration) *MemStore {
	return &MemStore{bySub: map[string]*User{}, window: window, now: time.Now}
}

// Seed adds or replaces a User.
func (s *MemStore) Seed(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := u
	s.bySub[u.OIDCSubject] = &c
}

func (s *MemStore) BySubject(_ context.Context, subject string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.bySub[subject]
	if !ok {
		return nil, ErrNotFound
	}
	c := *u
	return &c, nil
}

func (s *MemStore) Create(_ context.Context, c *Claims) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.bySub[c.Subject]; ok { // a concurrent first call won
		cp := *u
		return &cp, nil
	}
	now := s.now()
	u := &User{
		ID:          newUUID(),
		OIDCSubject: c.Subject,
		DisplayName: DefaultDisplayName(c),
		Email:       c.Email,
		Status:      Active,
		Onboarding:  Onboarding{EndsAt: now.Add(s.window)},
		Meta:        map[string]any{},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	s.bySub[c.Subject] = u
	cp := *u
	return &cp, nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

var (
	adjectives = []string{"Amazing", "Brave", "Calm", "Curious", "Gentle", "Kind", "Lucky", "Merry", "Noble", "Sunny"}
	animals    = []string{"Koel", "Heron", "Otter", "Lynx", "Finch", "Panda"}
)

// DefaultDisplayName follows data-model.md, User, note 5, in a simplified way:
// an adjective and the first given name (the given_name claim, or else the
// first word of name that is not an initial), at most 64 characters. With no
// usable Latin-script name it is an adjective and an animal. The docs also ask
// for matching initials where possible; that is not done here.
func DefaultDisplayName(c *Claims) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(c.Subject))
	sum := h.Sum32()
	adj := adjectives[int(sum)%len(adjectives)]
	name := adj + " " + animals[int(sum/7)%len(animals)]
	if first := firstGivenName(c); first != "" {
		name = adj + " " + first
	}
	r := []rune(name)
	if len(r) > 64 {
		r = r[:64]
	}
	return string(r)
}

func firstGivenName(c *Claims) string {
	if w := latinWord(strings.TrimSpace(c.GivenName)); w != "" {
		return w
	}
	for _, w := range strings.Fields(c.Name) {
		if isInitial(w) {
			continue
		}
		if l := latinWord(w); l != "" {
			return l
		}
	}
	return ""
}

func isInitial(w string) bool {
	return len([]rune(strings.TrimSuffix(w, "."))) == 1
}

// latinWord returns w if it is made only of Latin letters, or "" otherwise.
func latinWord(w string) string {
	if w == "" {
		return ""
	}
	for _, r := range w {
		if !unicode.Is(unicode.Latin, r) {
			return ""
		}
	}
	return w
}

// SeedDemoUsers adds three users for a local demo: asha (active, on-boarded),
// sam (suspended) and gone (erased). Their dev tokens are dev:asha, dev:sam and
// dev:gone.
func SeedDemoUsers(s *MemStore) {
	now := time.Now()
	finished := now.Add(-48 * time.Hour)
	legal := "Asha Rao"
	dob := "2004-05-17"
	minor := false
	s.Seed(User{
		ID: "6f1c2b7e-4a9d-4c51-8e3f-1b2a3c4d5e6f", OIDCSubject: "asha",
		LegalName: &legal, DisplayName: "Amazing Asha", DateOfBirth: &dob, IsMinor: &minor,
		Email: "asha@example.ac.in", Status: Active,
		Onboarding: Onboarding{FinishedAt: &finished, EndsAt: finished.Add(7 * 24 * time.Hour)},
		Meta:       map[string]any{}, CreatedAt: finished.Add(-time.Hour), UpdatedAt: finished,
	})
	s.Seed(User{
		ID: "0b6d6f0e-2c1a-4d58-9a4e-7a1b2c3d4e5f", OIDCSubject: "sam",
		DisplayName: "Brave Sam", Email: "sam@example.ac.in", Status: Suspended,
		Onboarding: Onboarding{EndsAt: now.Add(24 * time.Hour)},
		Meta:       map[string]any{}, CreatedAt: now, UpdatedAt: now,
	})
	s.Seed(User{
		ID: "9d2e1f3a-5b6c-4e7d-8f90-a1b2c3d4e5f6", OIDCSubject: "gone",
		DisplayName: "erased user", Email: "", Status: Erased,
		Onboarding: Onboarding{EndsAt: now}, Meta: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	})
}
