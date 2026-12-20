// Package ist holds the universal time rule (commons docs/conduct.md, rule 1;
// docs/api.md section 1, Time).
//
//   - Output is always ISO 8601 with the +05:30 offset, never Z.
//   - Input must carry an explicit offset. Any offset, Z included, names one
//     instant and is accepted and converted. Input without one is rejected.
//   - Dates without a time (date_of_birth) are YYYY-MM-DD.
package ist

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

// Zone is IST. India has no daylight saving time, so a fixed zone is exact
// and needs no time zone database on the host.
var Zone = time.FixedZone("IST", 5*60*60+30*60)

// Now is the current time in IST.
func Now() time.Time { return time.Now().In(Zone) }

// Format renders t as RFC 3339 in IST, for example 2027-01-10T09:00:00+05:30.
func Format(t time.Time) string { return t.In(Zone).Format(time.RFC3339) }

// ErrNoOffset is returned for a timestamp without an explicit offset.
var ErrNoOffset = errors.New("timestamp must carry an explicit offset, for example +05:30")

// Parse reads an RFC 3339 timestamp. The offset is mandatory.
func Parse(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		// time.Parse already refuses a value without an offset, because the
		// layout demands one. Name the rule for that common case.
		if _, err2 := time.Parse("2006-01-02T15:04:05", s); err2 == nil {
			return time.Time{}, ErrNoOffset
		}
		return time.Time{}, err
	}
	return t.In(Zone), nil
}

// Time is a timestamp that marshals to JSON in IST. The zero value marshals
// as null, so optional timestamps can use Time instead of *Time.
type Time struct{ time.Time }

// Of wraps t.
func Of(t time.Time) Time { return Time{t} }

// OfPtr wraps a nullable timestamp from the database.
func OfPtr(t *time.Time) Time {
	if t == nil {
		return Time{}
	}
	return Time{*t}
}

func (t Time) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(Format(t.Time))
}

func (t *Time) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*t = Time{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	p, err := Parse(s)
	if err != nil {
		return err
	}
	*t = Time{p}
	return nil
}

// DateLayout is the layout of a date without a time.
const DateLayout = "2006-01-02"

// ParseDate reads YYYY-MM-DD.
func ParseDate(s string) (time.Time, error) {
	return time.ParseInLocation(DateLayout, s, Zone)
}

// Today is the current date in IST.
func Today() time.Time {
	n := Now()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, Zone)
}
