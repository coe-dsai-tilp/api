package bundle

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// ManifestName is the file in the ZIP that lists the lessons. commons says that a
// bundle has a manifest, and what is in it, but not its name or form, so both are
// _(assumed)_:
//
//	{"items": [
//	  {"path": "week1/intro/", "title": "Welcome", "kind": "page", "flags": {"teaser": true}},
//	  {"path": "week1/sampling.pdf", "title": "Sampling", "kind": "pdf",
//	   "starts_at": "2027-01-11T09:00:00+05:30", "was": "week1/old-name.pdf"}
//	]}
//
// path is a file, or a folder with all that is in it. was is its path in the revision
// before, for a lesson that was renamed, so that it keeps its id and the progress of the
// learners. The path may go to a new lesson in the same upload. Authors do not choose ids.
const ManifestName = "manifest.json"

const (
	maxItems = 256 // the item number has two hex digits
	maxTitle = 200 // characters _(assumed)_
	maxKind  = 40
)

// Manifest is what an author writes.
type Manifest struct {
	Items Items `json:"items"`
}

// Items are the lessons in the order of the course.
type Items []Item

// Item is one lesson.
type Item struct {
	Path     string       `json:"path"`
	Title    string       `json:"title"`
	Kind     string       `json:"kind"`
	Flags    access.Flags `json:"flags"`
	StartsAt ist.Time     `json:"starts_at"`
	EndsAt   ist.Time     `json:"ends_at"`
	Was      string       `json:"was"`
}

func (b *Bundle) readManifest() error {
	at := -1
	for i, f := range b.Files {
		if f.Path == ManifestName {
			at = i
		}
	}
	if at < 0 {
		return refuse("There is no %s in the ZIP.", ManifestName)
	}
	if b.Files[at].Size > maxManifest {
		return refuse("%s is larger than %d MB.", ManifestName, maxManifest>>20)
	}
	r, err := b.entries[at].Open()
	if err != nil {
		return cmp.Or(b.in.err, refuse("%s is damaged.", ManifestName))
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, maxManifest+1))
	if err != nil {
		return cmp.Or(b.in.err, refuse("%s is damaged.", ManifestName))
	}
	if !utf8.Valid(raw) {
		return refuse("%s is not UTF-8.", ManifestName)
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\uFEFF"))))
	// A misspelt member would be lost without a word otherwise.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b.Manifest); err != nil {
		return unreadable("/manifest", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return refuse("%s has something after its end.", ManifestName)
	}
	return b.checkManifest()
}

// unreadable says in words of the author what is wrong with the JSON at pointer.
func unreadable(pointer string, err error) error {
	var p *web.Error
	var kind *json.UnmarshalTypeError
	var date *time.ParseError
	var bad faults
	switch {
	case errors.As(err, &p) && p.Extra["errors"] != nil:
		return p
	case errors.As(err, &p):
		bad.add(pointer, "%s", p.Detail)
	case errors.As(err, &date):
		bad.add(pointer, "%q is not a time. Write it like 2027-01-11T09:00:00+05:30.", short(date.Value))
	case errors.As(err, &kind):
		bad.add(pointer, "This has the wrong kind of value (%s, %s).", kind.Value, cmp.Or(kind.Field, "the whole"))
	default:
		bad.add(pointer, "%s cannot be read: %s.", ManifestName, strings.TrimPrefix(err.Error(), "json: "))
	}
	return bad.err()
}

// UnmarshalJSON reads the items one by one, so that a small file with a million of them
// does not fill the memory, and a fault can be named with its item.
func (l *Items) UnmarshalJSON(raw []byte) error {
	if *l != nil {
		return refuse("%s has items twice.", ManifestName)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return refuse("items in %s must be a list.", ManifestName)
	}
	*l = Items{}
	for dec.More() {
		if len(*l) == maxItems {
			return refuse("%s lists too many items. A run can have %d.", ManifestName, maxItems)
		}
		var it Item
		if err := dec.Decode(&it); err != nil {
			return unreadable(fmt.Sprintf("/manifest/items/%d", len(*l)), err)
		}
		*l = append(*l, it)
	}
	return nil
}

func (b *Bundle) checkManifest() error {
	var bad faults
	items := b.Manifest.Items
	if len(items) == 0 {
		return refuse("%s lists no items.", ManifestName)
	}
	has := map[string]bool{} // files, and folders with a file in them
	for _, f := range b.Files {
		has[f.Path] = true
	}
	for d := range b.folders {
		has[d+"/"] = true
	}
	paths, was := map[string]int{}, map[string]int{}
	for i := range items {
		items[i].Path, items[i].Was = norm.NFC.String(items[i].Path), norm.NFC.String(items[i].Was)
		it := items[i]
		at := func(member string) string { return fmt.Sprintf("/manifest/items/%d/%s", i, member) }
		switch {
		case it.Path == "":
			bad.add(at("path"), "path is required.")
		case it.Path == ManifestName:
			bad.add(at("path"), "%s is no lesson.", ManifestName)
		case !has[it.Path] && has[it.Path+"/"]:
			bad.add(at("path"), "%q is a folder. Write it with a / at the end.", short(it.Path))
		case !has[it.Path]:
			bad.add(at("path"), "%q is not in the ZIP.", short(it.Path))
		}
		if j, twice := paths[it.Path]; twice && it.Path != "" {
			bad.add(at("path"), "Item %d has the same path.", j)
		}
		paths[it.Path] = i
		if t := strings.TrimSpace(it.Title); t == "" || strings.ContainsFunc(t, unicode.IsControl) || utf8.RuneCountInString(t) > maxTitle {
			bad.add(at("title"), "title must have 1 to %d characters, on one line.", maxTitle)
		}
		if k := strings.TrimSpace(it.Kind); k == "" || strings.ContainsFunc(k, unicode.IsControl) || utf8.RuneCountInString(k) > maxKind {
			bad.add(at("kind"), "kind must have 1 to %d characters, such as page, pdf, slides or video.", maxKind)
		}
		if !it.StartsAt.IsZero() && !it.EndsAt.IsZero() && !it.EndsAt.After(it.StartsAt.Time) {
			bad.add(at("ends_at"), "ends_at must be after starts_at.")
		}
		for member, t := range map[string]ist.Time{"starts_at": it.StartsAt, "ends_at": it.EndsAt} {
			if !t.IsZero() && (t.Year() < 2000 || t.Year() > 2200) {
				bad.add(at(member), "%s is in the year %d.", member, t.Year())
			}
		}
		if it.Was != "" {
			if fault := checkName(it.Was); fault != "" {
				bad.add(at("was"), "%q: %s", short(it.Was), fault)
			}
			if j, twice := was[it.Was]; twice {
				bad.add(at("was"), "Item %d was that one too.", j)
			}
			was[it.Was] = i
		}
	}
	return bad.err()
}

// Lesson is one item as the manifest of a revision keeps it. was stays with it, so that
// uploading the same manifest again does not rename a second time.
type Lesson struct {
	access.Item
	Was string `json:"was,omitempty"`
}

// Number gives every lesson its id, ccc-rrr-ii. runShort is ccc-rrr. before are the
// lessons of the current revision: one with the same path keeps its id, and one with a was
// takes the id of the lesson that had that path. used are the ids of all revisions so far.
// None of them is given to a new lesson, as progress may hang on it _(assumed)_.
func (b *Bundle) Number(runShort string, before []Lesson, used []string) ([]Lesson, error) {
	at := map[string]Lesson{}
	taken := map[string]bool{}
	for _, l := range before {
		at[l.Path] = l
		taken[l.ItemID] = true
	}
	for _, id := range used {
		taken[id] = true
	}
	items := b.Manifest.Items
	ids := make([]string, len(items))
	given := map[string]bool{}
	var bad faults
	// The renamed ones first: a new lesson may stand at the path that one had.
	for i, it := range items {
		// Without a revision before, such as in a copy for a new run, there is no id
		// to keep.
		if it.Was == "" || at[it.Path].Was == it.Was || len(before) == 0 {
			continue
		}
		old, ok := at[it.Was]
		if !ok {
			bad.add(fmt.Sprintf("/manifest/items/%d/was", i), "The current revision has no lesson at %q.", short(it.Was))
			continue
		}
		ids[i] = old.ItemID
		given[old.ItemID] = true
	}
	kept := map[string]bool{}
	for i, it := range items {
		// Not if a rename put another lesson there.
		if ids[i] == "" || ids[i] == at[it.Path].ItemID {
			kept[it.Path] = true
		}
	}
	for i, it := range items {
		// It may be left over from before, on a lesson that is new now, or it may be
		// meant again. A wrong guess would give the progress of learners to another
		// lesson.
		l, old := at[it.Path], at[it.Was]
		if it.Was == "" || l.Was != it.Was {
			continue
		}
		if given[l.ItemID] || old.ItemID != "" && !given[old.ItemID] && !kept[it.Was] {
			bad.add(fmt.Sprintf("/manifest/items/%d/was", i), "The current revision has this rename already, and lessons have moved since. Take this was away if %q is a new lesson or the one it was before. Else rename in two uploads.", short(it.Path))
		}
	}
	if err := bad.err(); err != nil {
		return nil, err
	}
	for i, it := range items {
		if id := at[it.Path].ItemID; ids[i] == "" && id != "" && !given[id] {
			ids[i] = id
			given[id] = true
		}
	}
	out := make([]Lesson, len(items))
	next := 0
	for i, it := range items {
		for ids[i] == "" {
			if next == maxItems {
				return nil, refuse("The run has used all %d item numbers, also those of lessons that are gone.", maxItems)
			}
			if n := fmt.Sprintf("%s-%02x", runShort, next); !taken[n] {
				ids[i] = n
			}
			next++
		}
		out[i] = Lesson{Was: it.Was, Item: access.Item{ItemID: ids[i], Title: strings.TrimSpace(it.Title), Kind: strings.TrimSpace(it.Kind), Path: it.Path, Flags: it.Flags}}
		if !it.StartsAt.IsZero() {
			out[i].StartsAt = &items[i].StartsAt.Time
		}
		if !it.EndsAt.IsZero() {
			out[i].EndsAt = &items[i].EndsAt.Time
		}
	}
	return out, nil
}
