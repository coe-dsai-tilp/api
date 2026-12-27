package runs

import (
	"testing"
	"time"
)

func at(t time.Time) *time.Time { return &t }

func TestImplied(t *testing.T) {
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	d := Dates{
		EnrolOpensAt: at(now.Add(-48 * time.Hour)),
		StartsAt:     at(now.Add(24 * time.Hour)),
		EndsAt:       at(now.Add(72 * time.Hour)),
	}
	cases := []struct {
		t    time.Time
		want string
	}{
		{now.Add(-72 * time.Hour), "scheduled"},
		{now.Add(-48 * time.Hour), "enrolling"}, // at enrol_opens_at exactly
		{now, "enrolling"},
		{now.Add(24 * time.Hour), "running"},
		{now.Add(72 * time.Hour), "closed"},
	}
	for _, c := range cases {
		if got := Implied(d, c.t); got != c.want {
			t.Errorf("Implied at %v = %s, want %s", c.t, got, c.want)
		}
	}
	// Self-paced: no ends_at, never closed.
	d.EndsAt = nil
	if got := Implied(d, now.Add(1000*time.Hour)); got != "running" {
		t.Errorf("self-paced = %s, want running", got)
	}
}

func TestMissingForApproval(t *testing.T) {
	one := 1
	if m := MissingForApproval(nil, Dates{}); len(m) != 4 || m[0] != "current_rev" {
		t.Errorf("missing = %v", m)
	}
	now := time.Now()
	d := Dates{StartsAt: &now, EnrolOpensAt: &now, EnrolClosesAt: &now}
	if m := MissingForApproval(&one, d); len(m) != 0 {
		t.Errorf("missing = %v, want none (ends_at null is self-paced)", m)
	}
}

func TestRestoreTo(t *testing.T) {
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	d := Dates{EnrolOpensAt: at(now.Add(-48 * time.Hour)), StartsAt: at(now.Add(-time.Hour))}
	if got := RestoreTo("enrolling", d, now); got != "running" {
		t.Errorf("enrolling with start passed = %s, want running", got)
	}
	if got := RestoreTo("running", d, now); got != "running" {
		t.Errorf("dates not changed = %s, want running", got)
	}
	// The dates were moved to later while it was suspended.
	later := Dates{EnrolOpensAt: at(now.Add(time.Hour)), StartsAt: at(now.Add(48 * time.Hour)), EndsAt: at(now.Add(72 * time.Hour))}
	for _, kept := range []string{"scheduled", "enrolling", "running", "closed"} {
		if got := RestoreTo(kept, later, now); got != "scheduled" {
			t.Errorf("%s with later dates = %s, want scheduled", kept, got)
		}
	}
	d.EndsAt = at(now.Add(time.Hour))
	if got := RestoreTo("closed", d, now); got != "running" {
		t.Errorf("closed with a later end = %s, want running", got)
	}
	if got := RestoreTo("submitted", d, now); got != "submitted" {
		t.Errorf("submitted = %s", got)
	}
	if got := RestoreTo("archived", d, now); got != "archived" {
		t.Errorf("archived = %s", got)
	}
}
