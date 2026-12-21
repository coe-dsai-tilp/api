package runs

import (
	"testing"
	"time"
)

func TestStatusAtISTBoundaries(t *testing.T) {
	z := time.FixedZone("IST", 5*60*60+30*60)
	opens := time.Date(2027, 1, 5, 9, 0, 0, 0, z)
	starts := time.Date(2027, 1, 10, 9, 0, 0, 0, z)
	ends := time.Date(2027, 4, 10, 23, 59, 0, 0, z)
	cases := []struct {
		at   time.Time
		want string
	}{{opens.Add(-time.Nanosecond), "scheduled"}, {opens, "enrolling"}, {starts.Add(-time.Nanosecond), "enrolling"}, {starts, "running"}, {ends.Add(-time.Nanosecond), "running"}, {ends, "closed"}}
	for _, tc := range cases {
		if got := StatusAt(&starts, &opens, &ends, tc.at); got != tc.want {
			t.Errorf("StatusAt(%s)=%s, want %s", tc.at.Format(time.RFC3339), got, tc.want)
		}
	}
}
