package bundle

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"slices"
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
//	{"version": 1, "was_in": 3, "items": [
//	  {"path": "week1/intro/", "title": "Welcome", "kind": "page", "flags": {"teaser": true}},
//	  {"path": "week1/sampling.pdf", "title": "Sampling", "kind": "pdf",
//	   "starts_at": "2027-01-11T09:00:00+05:30", "was": "week1/old-name.pdf"}
//	]}
//
// path is a file, or a folder with all that is in it, whose index.html opens first. was is for a lesson that was renamed:
// its path in revision was_in, so that it keeps its id and the progress of the learners.
// The path may go to a new lesson in the same upload. Authors do not choose ids.
const ManifestName = "manifest.json"

const (
	maxItems = 256 // the item number has two hex digits
	maxTitle = 200 // characters _(assumed)_
)

// kinds are what a lesson can be _(assumed)_. Quizzes are not built yet.
var kinds = []string{"page", "pdf", "slides", "video", "audio", "notebook"}

// Manifest is what an author writes.
type Manifest struct {
	Version int   `json:"version"`
	Items   Items `json:"items"`
	WasIn   int   `json:"was_in"`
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
		for _, f := range b.Files {
			if strings.EqualFold(path.Base(f.Path), ManifestName) && path.Base(f.Path) != ManifestName {
				return refuse("Rename %q to %s, in small letters.", short(f.Path), ManifestName)
			}
			if d, ok := strings.CutSuffix(f.Path, "/"+ManifestName); ok {
				return refuse("%s is in the folder %q. Make the ZIP of what is in that folder.", ManifestName, short(d))
			}
		}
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
	raw = bytes.TrimPrefix(raw, []byte("\uFEFF"))
	if err := checkKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	// A misspelt member would be lost without a word otherwise.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b.Manifest); err != nil {
		return unreadable("/manifest", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return refuse("%s has something after its end.", ManifestName)
	}
	if b.Manifest.Version != 1 {
		var bad faults
		bad.add("/manifest/version", "version must be 1. It is the version of this format, not of the course.")
		return bad.err()
	}
	// It is for us. Learners must not get it, as it names the hidden lessons.
	b.Files, b.entries = slices.Delete(b.Files, at, at+1), slices.Delete(b.entries, at, at+1)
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
	case errors.As(err, &kind) && kind.Type == reflect.TypeFor[string]() && kind.Field == "":
		bad.add(pointer, "starts_at and ends_at must be text, like \"2027-01-11T09:00:00+05:30\", not %s.", kind.Value)
	case errors.As(err, &kind):
		bad.add(pointer, "This has the wrong kind of value (%s, %s).", kind.Value, cmp.Or(kind.Field, "the whole"))
	case strings.Contains(err.Error(), `unknown field "modules"`):
		bad.add(pointer, "modules are not supported yet. List all lessons in items.")
	default:
		bad.add(pointer, "%s cannot be read: %s.", ManifestName, strings.TrimPrefix(err.Error(), "json: "))
	}
	return bad.err()
}

// UnmarshalJSON reads the items one by one, so that a small file with a million of them
// does not fill the memory, and a fault can be named with its item.
func (l *Items) UnmarshalJSON(raw []byte) error {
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
		case checkName(it.Path) != "":
			bad.add(at("path"), "%q: %s", short(it.Path), checkName(it.Path))
		case !has[it.Path] && has[it.Path+"/"]:
			bad.add(at("path"), "%q is a folder. Write it with a / at the end.", short(it.Path))
		case !has[it.Path]:
			bad.add(at("path"), "%q is not in the ZIP.", short(it.Path))
		case strings.HasSuffix(it.Path, "/") && !has[it.Path+"index.html"]:
			bad.add(at("path"), "%q has no index.html. That is the page that opens first.", short(it.Path))
		}
		if j, twice := paths[it.Path]; twice && it.Path != "" {
			bad.add(at("path"), "Item %d has the same path.", j)
		}
		paths[it.Path] = i
		if t := strings.TrimSpace(it.Title); t == "" || strings.ContainsFunc(t, unicode.IsControl) || utf8.RuneCountInString(t) > maxTitle {
			bad.add(at("title"), "title must have 1 to %d characters, on one line.", maxTitle)
		}
		if !slices.Contains(kinds, it.Kind) {
			bad.add(at("kind"), "kind must be one of %s.", strings.Join(kinds, ", "))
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
	if b.Manifest.WasIn < 0 || b.Manifest.WasIn == 0 && len(was) > 0 {
		bad.add("/manifest/was_in", "was_in is the number of the revision that has the paths in was.")
	}
	// The two could differ in who may see them.
	for i, it := range items {
		if !has[it.Path] {
			continue // said above. Only the names in the ZIP are known to be short and to have an end
		}
		if in, ok := lessonOf(strings.TrimSuffix(it.Path, "/"), paths); ok && in != i {
			bad.add(fmt.Sprintf("/manifest/items/%d/path", i), "%q is inside of item %d. A lesson cannot be in another.", short(it.Path), in)
		}
	}
	// Learners could not open such a file, as access is decided by lesson.
	for _, f := range b.Files {
		if len(bad) >= maxFaults {
			break
		}
		if _, ok := lessonOf(f.Path, paths); !ok {
			bad.add("/bundle", "%q: it belongs to no lesson. Put it into the folder of one, or leave it out.", short(f.Path))
		}
	}
	return bad.err()
}

// lessonOf finds the item that holds the file, or whose folder does. name has passed checkName.
func lessonOf(name string, lessons map[string]int) (int, bool) {
	for d := path.Dir(name); d != "." && d != "/"; d = path.Dir(d) {
		if i, ok := lessons[d+"/"]; ok {
			return i, true
		}
	}
	i, ok := lessons[name]
	return i, ok
}

// Lesson is one item as the manifest of a revision keeps it. was and was_in stay with it,
// so that a rename that is sent again is known.
type Lesson struct {
	access.Item
	Was   string `json:"was,omitempty"`
	WasIn int    `json:"was_in,omitempty"`
}

// Number gives every lesson its id, ccc-rrr-ii. runShort is ccc-rrr. revisions are the
// lessons of every revision of the run so far, oldest first, and the last one is current.
// A lesson with the same path as in the current one keeps its id, and one with a was takes
// the id of the lesson that had that path. An id that was ever used is not given to a new
// lesson, as progress may hang on it _(assumed)_.
func (b *Bundle) Number(runShort string, revisions [][]Lesson) ([]Lesson, error) {
	at := map[string]Lesson{}
	taken := map[string]bool{}
	for _, r := range revisions {
		at = byPath(r)
		for _, l := range r {
			taken[l.ItemID] = true
		}
	}
	items := b.Manifest.Items
	ids := make([]string, len(items))
	given := map[string]bool{}
	apply, err := b.renames(revisions)
	if err != nil {
		return nil, err
	}
	var bad faults
	// The renamed ones first: a new lesson may stand at the path that one had.
	for i, it := range items {
		if it.Was == "" || !apply {
			continue
		}
		old, ok := at[it.Was]
		if !ok {
			bad.add(fmt.Sprintf("/manifest/items/%d/was", i), "Revision %d has no lesson at %q.", len(revisions), short(it.Was))
			continue
		}
		ids[i] = old.ItemID
		given[old.ItemID] = true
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
		out[i] = Lesson{Was: it.Was, WasIn: wasIn(it, b.Manifest.WasIn), Item: access.Item{ItemID: ids[i], Title: strings.TrimSpace(it.Title), Kind: it.Kind, Path: it.Path, Flags: it.Flags}}
		if !it.StartsAt.IsZero() {
			out[i].StartsAt = &items[i].StartsAt.Time
		}
		if !it.EndsAt.IsZero() {
			out[i].EndsAt = &items[i].EndsAt.Time
		}
	}
	return out, nil
}

func wasIn(it Item, revNo int) int {
	if it.Was == "" {
		return 0
	}
	return revNo
}

// renames says whether the renames of the manifest are still to be done. It never guesses,
// as a wrong guess gives the progress of learners to another lesson, and nobody notices.
// So a rename counts only for the current revision, and only once. The one exception is a
// ZIP that is sent again, while every lesson still has the id that it got then.
func (b *Bundle) renames(revisions [][]Lesson) (bool, error) {
	items, in, current := b.Manifest.Items, b.Manifest.WasIn, len(revisions)
	if !slices.ContainsFunc(items, func(it Item) bool { return it.Was != "" }) {
		return false, nil
	}
	if current == 0 {
		var bad faults
		bad.add("/manifest/was_in", "This run has no revision yet, so nothing can be renamed. Take was_in and every was away.")
		return false, bad.err()
	}
	at := byPath(revisions[current-1])
	if in == current {
		var bad faults
		kept := map[string]bool{} // the lessons of the current revision that this one goes on with
		for _, it := range items {
			kept[it.Path], kept[it.Was] = true, true
		}
		for i, it := range items {
			// Or the lesson was renamed again, and still names the path before the last one.
			left := slices.ContainsFunc(revisions[current-1], func(l Lesson) bool { return l.Was == it.Was && !kept[l.Path] })
			if it.Was != "" && (at[it.Path].Was == it.Was || left) {
				// Both ways are said, as the wrong one moves ids.
				bad.add(fmt.Sprintf("/manifest/items/%d/was", i), "Revision %d has this rename already. If nothing was renamed since then, take every was away. If something was, first upload the course as it is in revision %d, without any was. Then upload this one with only the new renames, and was_in %d.", current, current, current+1)
			}
		}
		return true, bad.err()
	}
	if in < current {
		then := byPath(revisions[in]) // revision in+1, the first after it
		same := len(then) == len(items)
		for _, it := range items {
			l, ok := then[it.Path]
			same = same && ok && l.Was == it.Was && l.WasIn == wasIn(it, in) && at[it.Path].ItemID == l.ItemID
		}
		if same {
			return false, nil
		}
	}
	var bad faults
	bad.add("/manifest/was_in", "was_in is %d, but the current revision is %d. Take every was away whose rename is done. Keep only renames of lessons in revision %d, and write that number.", in, current, current)
	return false, bad.err()
}

func byPath(lessons []Lesson) map[string]Lesson {
	at := map[string]Lesson{}
	for _, l := range lessons {
		at[l.Path] = l
	}
	return at
}

// checkKeys refuses a member that is there twice, or in other letters. The JSON package takes
// the last one without a word, so a hidden lesson could be shown.
func checkKeys(raw []byte) error {
	type object struct {
		seen map[string]bool // nil for a list
		key  bool            // a key comes next
	}
	var in []object
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		t, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return unreadable("/manifest", err)
		}
		top := len(in) - 1
		if d, ok := t.(json.Delim); ok && (d == '}' || d == ']') {
			in = in[:top]
			continue
		}
		if top >= 0 && in[top].seen != nil {
			if key, ok := t.(string); ok && in[top].key {
				// The JSON package takes other capitals, and some other letters, for the same.
				if strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") != "" {
					return refuse("%s: %q is not known. All names are in small letters.", ManifestName, short(key))
				}
				if in[top].seen[key] {
					return refuse("%s has %q twice in the same place.", ManifestName, short(key))
				}
				in[top].seen[key], in[top].key = true, false
				continue
			}
			in[top].key = true // after this value
		}
		switch t {
		case json.Delim('{'):
			in = append(in, object{seen: map[string]bool{}, key: true})
		case json.Delim('['):
			in = append(in, object{})
		}
	}
}
