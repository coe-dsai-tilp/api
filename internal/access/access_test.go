package access

import (
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/web"
)

func ptr[T any](v T) *T { return &v }

// TestDecide walks the rows of the flow 3 decision table.
func TestDecide(t *testing.T) {
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	run := func(mode string, audience *string) *catalogue.Run {
		return &catalogue.Run{AccessMode: mode, AccessAudience: audience, StartsAt: &past}
	}
	all, auditors := ptr("all"), ptr("run_auditor")
	plain := &Item{ItemID: "a"}
	notStarted := &Item{ItemID: "b", StartsAt: &future}
	preview := &Item{ItemID: "c", Flags: Flags{Preview: true}}
	previewLater := &Item{ItemID: "d", Flags: Flags{Preview: true}, StartsAt: &future}
	teaser := &Item{ItemID: "e", Flags: Flags{Teaser: true}}
	hidden := &Item{ItemID: "f", Flags: Flags{Hidden: true, Teaser: true}}

	anon := Caller{Anonymous: true}
	signedIn := Caller{ContentRead: true, PreviewRead: true} // run_auditor
	learner := Caller{Enrolled: true, ContentRead: true}
	staff := Caller{Staff: true}

	cases := []struct {
		row    int
		c      Caller
		run    *catalogue.Run
		item   *Item
		found  bool
		via    Via
		reason *web.Kind
	}{
		{1, staff, run("open", all), nil, false, "", nil},
		{2, staff, run("closed", nil), hidden, true, Gated, nil},
		{2, staff, run("closed", nil), notStarted, true, Gated, nil},
		{3, learner, run("open", all), hidden, false, "", nil},
		{4, anon, run("closed", nil), teaser, true, Public, nil},
		{5, learner, run("closed", nil), plain, true, Gated, nil},
		{6, learner, run("closed", nil), notStarted, true, None, &web.NotYetAvailable},
		{7, anon, run("open", all), notStarted, true, Public, nil},
		{8, anon, run("preview", all), preview, true, Public, nil},
		{9, signedIn, run("open", auditors), plain, true, Gated, nil},
		{10, signedIn, run("preview", auditors), preview, true, Gated, nil},
		{11, signedIn, run("open", auditors), notStarted, true, None, &web.NotYetAvailable},
		{11, signedIn, run("preview", auditors), previewLater, true, None, &web.NotYetAvailable},
		{12, anon, run("open", auditors), plain, true, None, &web.SignInRequired},
		{13, signedIn, run("preview", all), plain, true, None, &web.EnrolmentRequired},
		{13, signedIn, run("closed", nil), plain, true, None, &web.EnrolmentRequired},
		{13, anon, run("closed", nil), plain, true, None, &web.Unauthenticated},
	}
	for _, c := range cases {
		d := Decide(c.c, c.run, c.item, now)
		if d.Found != c.found || d.Via != c.via || (c.reason == nil) != (d.Reason == nil) ||
			(c.reason != nil && *c.reason != *d.Reason) {
			t.Errorf("row %d: got %+v", c.row, d)
		}
	}
}

func TestProblems(t *testing.T) {
	if p := (Decision{}).Problem(); p == nil || p.Kind != web.NotFound {
		t.Errorf("not found: %v", p)
	}
	at := time.Now()
	d := notYet(&at)
	if p := d.Problem(); p.Kind != web.NotYetAvailable || p.Extra["available_from"] == nil {
		t.Errorf("not yet: %v", p)
	}
	if n := none(web.Unauthenticated); n.Problem().Kind.Status != 401 || n.ReasonName() != "enrolment-required" {
		t.Errorf("anonymous row 13: %v %s", n.Problem(), n.ReasonName())
	}
	if (Decision{Found: true, Via: Gated}).Problem() != nil {
		t.Error("allowed has a problem")
	}
}

func TestParseRevision(t *testing.T) {
	rv, err := ParseRevision([]byte(`{"rev_no": 2, "item_ids": ["x-01", "x-02"],
		"schedule": {"x-02": {"starts_at": "2027-01-10T09:00:00+05:30", "ends_at": null}},
		"manifest": {"items": [{"item_id": "x-01", "title": "A", "path": "w1/a/", "flags": {"teaser": true}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if rv.RevNo != 2 || len(rv.Items) != 2 || !rv.Find("x-01").Flags.Teaser || rv.Find("x-02").StartsAt == nil {
		t.Fatalf("revision: %+v", rv)
	}
	if rv.FindByPath("w1/a/index.html").ItemID != "x-01" || rv.FindByPath("w1/b/x") != nil || rv.FindByPath("w1/ab") != nil {
		t.Error("FindByPath")
	}
	var nilRev *Revision
	if nilRev.Find("x") != nil {
		t.Error("nil revision")
	}
}
