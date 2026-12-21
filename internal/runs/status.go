package runs

import (
	"time"

	"github.com/coe-dsai-tilp/api/internal/catalogue"
)

// StatusAt returns the published Run state implied by its dates at instant t.
// Callers validate that required dates are present when they need to approve.
func StatusAt(startsAt, enrolOpensAt, endsAt *time.Time, t time.Time) string {
	if endsAt != nil && !t.Before(*endsAt) {
		return "closed"
	}
	if startsAt != nil && !t.Before(*startsAt) {
		return "running"
	}
	if enrolOpensAt != nil && !t.Before(*enrolOpensAt) {
		return "enrolling"
	}
	return "scheduled"
}

func statusFor(r *catalogue.Run, t time.Time) string {
	return StatusAt(r.StartsAt, r.EnrolOpensAt, r.EndsAt, t)
}
