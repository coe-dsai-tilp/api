// Package access decides who may read an item of a Run (commons docs/api.md
// flow 3, Decision table). It is the one place this rule lives: the
// outline, item reads, file reads, progress writes and the content host's
// auth subrequest all use it.
package access

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Via is how an item is read.
type Via string

const (
	Public Via = "public"
	Gated  Via = "gated"
	None   Via = "none"
)

// Flags are an item's manifest flags.
type Flags struct {
	Teaser  bool `json:"teaser"`
	Preview bool `json:"preview"`
	Hidden  bool `json:"hidden"`
}

// Item is one item of a revision, from its manifest and schedule.
type Item struct {
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Flags  Flags  `json:"flags"`
	// Scheduled times of the item; nil when the schedule has no entry.
	StartsAt *time.Time `json:"-"`
	EndsAt   *time.Time `json:"-"`
}

// Revision is the current revision of a Run, as far as reading needs it.
type Revision struct {
	RevNo    int
	S3Prefix string
	Items    []Item // in item_ids order
	byID     map[string]int
}

// Find returns the item with the id, or nil.
func (rv *Revision) Find(itemID string) *Item {
	if rv == nil {
		return nil
	}
	if i, ok := rv.byID[itemID]; ok {
		return &rv.Items[i]
	}
	return nil
}

// FindByPath returns the item whose path holds the file path, choosing the
// longest match, or nil.
func (rv *Revision) FindByPath(path string) *Item {
	if rv == nil {
		return nil
	}
	var best *Item
	for i := range rv.Items {
		p := rv.Items[i].Path
		if p == "" {
			continue
		}
		if path == strings.TrimSuffix(p, "/") || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			if best == nil || len(p) > len(best.Path) {
				best = &rv.Items[i]
			}
		}
	}
	return best
}

// revisionJSON is one entry of run.revisions (data model, Run revisions).
// The manifest's item list shape is _(assumed)_: manifest.items holds
// {item_id, title, kind, path, flags}. An item id without a manifest entry
// reads with empty fields and no flags.
type revisionJSON struct {
	RevNo    int      `json:"rev_no"`
	S3Prefix string   `json:"s3_prefix"`
	ItemIDs  []string `json:"item_ids"`
	Schedule map[string]struct {
		StartsAt *string `json:"starts_at"`
		EndsAt   *string `json:"ends_at"`
	} `json:"schedule"`
	Manifest struct {
		Items []Item `json:"items"`
	} `json:"manifest"`
}

func parseTime(s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, *s)
	if err != nil {
		return nil
	}
	return &t
}

// ParseRevision reads a revision entry.
func ParseRevision(raw []byte) (*Revision, error) {
	var rj revisionJSON
	if err := json.Unmarshal(raw, &rj); err != nil {
		return nil, err
	}
	manifest := map[string]Item{}
	for _, it := range rj.Manifest.Items {
		manifest[it.ItemID] = it
	}
	rv := &Revision{RevNo: rj.RevNo, S3Prefix: rj.S3Prefix, byID: map[string]int{}}
	for _, id := range rj.ItemIDs {
		it, ok := manifest[id]
		if !ok {
			it = Item{ItemID: id}
		}
		if s, ok := rj.Schedule[id]; ok {
			it.StartsAt, it.EndsAt = parseTime(s.StartsAt), parseTime(s.EndsAt)
		}
		rv.byID[id] = len(rv.Items)
		rv.Items = append(rv.Items, it)
	}
	return rv, nil
}

// CurrentRevision loads the Run's current revision, or nil if it has none.
func CurrentRevision(ctx context.Context, q db.Q, run *catalogue.Run) (*Revision, error) {
	if run.CurrentRev == nil {
		return nil, nil
	}
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT revisions -> (current_rev - 1) FROM run WHERE id = $1`, run.ID).Scan(&raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	return ParseRevision(raw)
}

// Caller is what the decision needs to know about who reads. Permissions
// are on the Run (api.md section 2), never role names.
type Caller struct {
	Anonymous bool
	// Staff holds run.write or run.approve on the Run (row 2).
	Staff bool
	// Enrolled holds content.read_enrolled (rows 5, 6).
	Enrolled bool
	// ContentRead holds content.read (row 9).
	ContentRead bool
	// PreviewRead holds preview.read (row 10).
	PreviewRead bool
}

// Decision is the outcome for one item.
type Decision struct {
	// Found is false when the item is 404 to this caller (rows 1 and 3).
	Found bool
	Via   Via
	// Reason is the problem a read would return, when Via is None.
	Reason *web.Kind
	// AvailableFrom is set with reason not-yet-available.
	AvailableFrom *time.Time
}

// Allowed reports a readable item.
func (d Decision) Allowed() bool { return d.Found && d.Via != None }

// Problem is the problem a read returns, or nil if it is allowed.
func (d Decision) Problem() *web.Error {
	if !d.Found {
		return web.Problem(web.NotFound, "No such item.")
	}
	if d.Via != None {
		return nil
	}
	switch *d.Reason {
	case web.SignInRequired:
		return web.Problem(web.SignInRequired, "Sign in to read this item.")
	case web.NotYetAvailable:
		p := web.Problem(web.NotYetAvailable, "This item is not available yet.")
		if d.AvailableFrom != nil {
			p.With("available_from", ist.Format(*d.AvailableFrom))
		}
		return p
	default:
		if *d.Reason == web.Unauthenticated {
			return web.Problem(web.Unauthenticated, "Sign in and enrol to read this item.")
		}
		return web.Problem(web.EnrolmentRequired, "Enrol in this run to read this item.")
	}
}

// ReasonName is the ReadInfo reason (api.md section 3, ReadInfo): the
// problem type a read would return. An anonymous caller who would need an
// enrolment gets 401 on a read, and reason enrolment-required here.
func (d Decision) ReasonName() string {
	if d.Reason == nil {
		return ""
	}
	if *d.Reason == web.Unauthenticated {
		return web.EnrolmentRequired.Suffix
	}
	return d.Reason.Suffix
}

func none(k web.Kind) Decision { return Decision{Found: true, Via: None, Reason: &k} }

func notYet(at *time.Time) Decision {
	d := none(web.NotYetAvailable)
	d.AvailableFrom = at
	return d
}

// Decide applies the decision table of flow 3 to one item of a visible
// Run. item is nil when the id is not in the current item_ids (row 1).
//
// An item with no schedule entry is available from the Run's starts_at
// (data model, Schedule); a Run with no starts_at puts no gate on it
// _(assumed)_.
func Decide(c Caller, run *catalogue.Run, item *Item, now time.Time) Decision {
	if item == nil { // 1
		return Decision{}
	}
	if c.Staff { // 2
		return Decision{Found: true, Via: Gated}
	}
	if item.Flags.Hidden { // 3
		return Decision{}
	}
	if item.Flags.Teaser { // 4
		return Decision{Found: true, Via: Public}
	}
	start := item.StartsAt
	if start == nil {
		start = run.StartsAt
	}
	started := start == nil || !now.Before(*start)

	if c.Enrolled { // 5, 6
		if started {
			return Decision{Found: true, Via: Gated}
		}
		return notYet(start)
	}
	audience := ""
	if run.AccessAudience != nil {
		audience = *run.AccessAudience
	}
	mode := run.AccessMode
	if mode == "open" && audience == "all" { // 7
		return Decision{Found: true, Via: Public}
	}
	if mode == "preview" && audience == "all" && item.Flags.Preview { // 8
		return Decision{Found: true, Via: Public}
	}
	row9 := mode == "open" && audience == "run_auditor"
	row10 := mode == "preview" && audience == "run_auditor" && item.Flags.Preview
	if (row9 && c.ContentRead) || (row10 && c.PreviewRead) {
		if started { // 9, 10
			return Decision{Found: true, Via: Gated}
		}
		return notYet(start) // 11
	}
	if (row9 || row10) && c.Anonymous { // 12
		return none(web.SignInRequired)
	}
	if c.Anonymous { // 13
		return none(web.Unauthenticated)
	}
	return none(web.EnrolmentRequired)
}

// CallerFor works out the caller's permissions on the Run.
func CallerFor(ctx context.Context, q db.Q, userID string, run *catalogue.Run) (Caller, error) {
	if userID == "" {
		return Caller{Anonymous: true}, nil
	}
	chain := run.Chain()
	var c Caller
	var err error
	if c.Staff, err = authz.AnyOf(ctx, q, userID, []string{"run.write", "run.approve"}, chain); err != nil {
		return c, err
	}
	if c.Enrolled, err = authz.Allowed(ctx, q, userID, "content.read_enrolled", chain); err != nil {
		return c, err
	}
	if c.ContentRead, err = authz.Allowed(ctx, q, userID, "content.read", chain); err != nil {
		return c, err
	}
	if c.PreviewRead, err = authz.Allowed(ctx, q, userID, "preview.read", chain); err != nil {
		return c, err
	}
	return c, nil
}

// CanReadItem is the shared check: may the User (empty for anonymous) read
// the item of the Run now? The Run must already be visible to the caller.
// It returns the decision, so callers can answer with its problem.
func CanReadItem(ctx context.Context, q db.Q, userID string, run *catalogue.Run, itemID string) (Decision, *Item, error) {
	rv, err := CurrentRevision(ctx, q, run)
	if err != nil {
		return Decision{}, nil, err
	}
	c, err := CallerFor(ctx, q, userID, run)
	if err != nil {
		return Decision{}, nil, err
	}
	item := rv.Find(itemID)
	return Decide(c, run, item, time.Now()), item, nil
}
