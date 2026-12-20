package ist

import (
	"encoding/json"
	"testing"
	"time"
)

func TestFormatIsAlwaysIST(t *testing.T) {
	utc := time.Date(2027, 1, 10, 3, 30, 0, 0, time.UTC)
	if got, want := Format(utc), "2027-01-10T09:00:00+05:30"; got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"2027-01-10T09:00:00+05:30", "2027-01-10T09:00:00+05:30", false},
		{"2027-01-10T03:30:00Z", "2027-01-10T09:00:00+05:30", false},
		{"2027-01-10T04:30:00+01:00", "2027-01-10T09:00:00+05:30", false},
		{"2027-01-10T09:00:00", "", true},
		{"10 Jan 2027", "", true},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("Parse(%q) accepted, want an error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("Parse(%q): %v", c.in, err)
			continue
		}
		if Format(got) != c.want {
			t.Errorf("Parse(%q) = %s, want %s", c.in, Format(got), c.want)
		}
	}
	if _, err := Parse("2027-01-10T09:00:00"); err != ErrNoOffset {
		t.Errorf("no offset: err = %v, want ErrNoOffset", err)
	}
}

func TestTimeJSON(t *testing.T) {
	b, _ := json.Marshal(struct {
		A Time `json:"a"`
		B Time `json:"b"`
	}{A: Of(time.Date(2027, 1, 10, 3, 30, 0, 0, time.UTC))})
	if got, want := string(b), `{"a":"2027-01-10T09:00:00+05:30","b":null}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	var v struct{ A Time }
	if err := json.Unmarshal([]byte(`{"A":"2027-01-10T09:00:00"}`), &v); err == nil {
		t.Fatal("unmarshal accepted a timestamp with no offset")
	}
}
