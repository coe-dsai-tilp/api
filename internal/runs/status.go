package runs

import (
	"time"

	"github.com/coe-dsai-tilp/api/internal/catalogue"
)

// Dates are the Run dates that decide its status.
type Dates struct {
	StartsAt      *time.Time
	EndsAt        *time.Time
	EnrolOpensAt  *time.Time
	EnrolClosesAt *time.Time
}

// DatesOf reads the dates of a Run.
func DatesOf(r *catalogue.Run) Dates {
	return Dates{StartsAt: r.StartsAt, EndsAt: r.EndsAt, EnrolOpensAt: r.EnrolOpensAt, EnrolClosesAt: r.EnrolClosesAt}
}

// Implied is the status the dates imply at t (api.md section 5.4, Run
// states): closed if ends_at is set and t >= ends_at; else running if
// t >= starts_at; else enrolling if t >= enrol_opens_at; else scheduled. A
// null ends_at is a self-paced Run, which never closes _(assumed)_.
func Implied(d Dates, t time.Time) string {
	switch {
	case d.EndsAt != nil && !t.Before(*d.EndsAt):
		return "closed"
	case d.StartsAt != nil && !t.Before(*d.StartsAt):
		return "running"
	case d.EnrolOpensAt != nil && !t.Before(*d.EnrolOpensAt):
		return "enrolling"
	default:
		return "scheduled"
	}
}

// MissingForApproval lists what approval needs and the Run lacks: a
// current_rev of 1 or more, and starts_at, enrol_opens_at, enrol_closes_at.
func MissingForApproval(currentRev *int, d Dates) []string {
	missing := []string{}
	if currentRev == nil || *currentRev < 1 {
		missing = append(missing, "current_rev")
	}
	if d.StartsAt == nil {
		missing = append(missing, "starts_at")
	}
	if d.EnrolOpensAt == nil {
		missing = append(missing, "enrol_opens_at")
	}
	if d.EnrolClosesAt == nil {
		missing = append(missing, "enrol_closes_at")
	}
	return missing
}

// dateMoving reports the statuses whose status follows the dates when a
// date changes, also backward (decided 2026-12-17).
func dateMoving(status string) bool {
	switch status {
	case "scheduled", "enrolling", "running", "closed":
		return true
	}
	return false
}

// RestoreTo is where restore takes a suspended Run. If the kept status
// follows the dates, that is the status they imply now, also an earlier one:
// they may have changed while it was suspended. submitted, archived and the
// others return as they were.
func RestoreTo(kept string, d Dates, t time.Time) string {
	if dateMoving(kept) {
		return Implied(d, t)
	}
	return kept
}
