package httpx

import (
	"encoding/json"
	"fmt"
	"time"
)

// IST is the one time zone of the platform (docs/conduct.md, universal rule 1).
var IST = time.FixedZone("IST", 5*60*60+30*60)

// Time is a timestamp that always prints as ISO 8601 with the +05:30 offset,
// never Z (api.md section 1, Time). On input an explicit offset is required.
type Time struct{ time.Time }

// NewTime converts t to IST.
func NewTime(t time.Time) Time { return Time{t.In(IST)} }

// TimePtr converts an optional time. nil stays nil, so it prints as null.
func TimePtr(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	v := NewTime(*t)
	return &v
}

// MarshalJSON always writes the IST offset.
func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.In(IST).Format(time.RFC3339))
}

// UnmarshalJSON rejects input without an explicit offset.
func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("timestamp must be a string: %w", err)
	}
	v, err := ParseTimestamp(s)
	if err != nil {
		return err
	}
	t.Time = v
	return nil
}

// ParseTimestamp parses an ISO 8601 timestamp that carries an explicit offset
// (Z or +hh:mm) and converts it to IST. Input without an offset is an error;
// the caller answers 422 validation.
func ParseTimestamp(s string) (time.Time, error) {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf(
			"timestamp %q must be ISO 8601 with an explicit offset, for example 2027-01-10T09:00:00+05:30", s)
	}
	return v.In(IST), nil
}
