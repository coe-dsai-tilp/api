package publish

import (
	"fmt"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/bundle"
	"github.com/coe-dsai-tilp/api/internal/ist"
)

// revision is one entry of run.revisions, as far as a build needs it.
type revision struct {
	RevNo    int              `json:"rev_no"`
	S3Prefix string           `json:"s3_prefix"`
	ItemIDs  []string         `json:"item_ids"`
	Schedule map[string]dates `json:"schedule"`
	Manifest struct {
		Items []bundle.Lesson `json:"items"`
	} `json:"manifest"`
}

// dates is one entry of a schedule.
type dates struct {
	StartsAt *string `json:"starts_at"`
	EndsAt   *string `json:"ends_at"`
}

func (d dates) same(e dates) bool {
	return sameTime(d.StartsAt, e.StartsAt) && sameTime(d.EndsAt, e.EndsAt)
}

func sameTime(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, err1 := time.Parse(time.RFC3339Nano, *a)
	y, err2 := time.Parse(time.RFC3339Nano, *b)
	return *a == *b || err1 == nil && err2 == nil && x.Equal(y)
}

// lessonsOf has the lessons of each revision. An id that the manifest does not explain is
// there too, as it must not be given to another lesson.
func lessonsOf(revisions []revision) [][]bundle.Lesson {
	out := make([][]bundle.Lesson, len(revisions))
	for i, r := range revisions {
		known := map[string]bool{}
		for _, l := range r.Manifest.Items {
			known[l.ItemID] = true
			out[i] = append(out[i], l)
		}
		for _, id := range r.ItemIDs {
			if !known[id] {
				var l bundle.Lesson
				l.ItemID = id
				out[i] = append(out[i], l)
			}
		}
	}
	return out
}

// setByHand has the ids whose dates were set in the UI, and not by a manifest. Revisions do
// not say so, but it can be seen: new dates make a revision with the files of the one before
// it, and a build never does.
func setByHand(revisions []revision) map[string]bool {
	hand := map[string]bool{}
	for i := 1; i < len(revisions); i++ {
		old, r := revisions[i-1], revisions[i]
		sameFiles := r.S3Prefix != "" && strings.TrimSuffix(r.S3Prefix, "/") == strings.TrimSuffix(old.S3Prefix, "/")
		if old.S3Prefix == "" { // it is in runs/<run>/<rev_no>/ then, and the API writes that into the next one
			sameFiles = strings.HasSuffix(strings.TrimSuffix(r.S3Prefix, "/"), fmt.Sprintf("/%d", old.RevNo))
		}
		if !sameFiles {
			continue
		}
		for id, d := range r.Schedule {
			if before, ok := old.Schedule[id]; !ok || !before.same(d) {
				hand[id] = true
			}
		}
	}
	return hand
}

// datesOf makes the schedule. Dates that were set in the UI win over those of the manifest
// (data-model.md, Schedule), for the lesson as a whole. All others come from the manifest
// alone, so that an author can also take a date away. An entry without dates is kept: the
// UI makes one when someone removes the dates.
func datesOf(revisions []revision, lessons []bundle.Lesson) (map[string]dates, []any) {
	schedule := map[string]dates{}
	var warnings []any
	hand := setByHand(revisions)
	for i, l := range lessons {
		var d dates
		if l.StartsAt != nil {
			s := ist.Format(*l.StartsAt)
			d.StartsAt = &s
		}
		if l.EndsAt != nil {
			s := ist.Format(*l.EndsAt)
			d.EndsAt = &s
		}
		if hand[l.ItemID] {
			if old, ok := revisions[len(revisions)-1].Schedule[l.ItemID]; ok {
				if d != (dates{}) && !d.same(old) {
					warnings = append(warnings, warning{fmt.Sprintf("/manifest/items/%d", i),
						fmt.Sprintf("The dates of %q in %s were not used, as other dates were set for it in the course run.", l.Title, bundle.ManifestName)})
				}
				schedule[l.ItemID] = old
				continue
			}
		}
		if d != (dates{}) {
			schedule[l.ItemID] = d
		}
	}
	return schedule, warnings
}

// placed tells the author which lesson went where. A manifest can be wrong in a way that
// nobody else can notice.
type placed struct {
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
	Path   string `json:"path"`
	Change string `json:"change"` // new, kept or moved
}

// changes compares the lessons with those of the current revision. It warns about each
// that is gone.
func changes(revisions []revision, lessons []bundle.Lesson) (items []placed, gone []any) {
	old := map[string]bundle.Lesson{}
	if n := len(revisions); n > 0 {
		for _, l := range lessonsOf(revisions[n-1:])[0] {
			old[l.ItemID] = l
		}
	}
	for _, l := range lessons {
		p := placed{l.ItemID, l.Title, l.Path, "new"}
		if before, ok := old[l.ItemID]; ok {
			p.Change = "kept"
			if before.Path != l.Path {
				p.Change = "moved"
			}
			delete(old, l.ItemID)
		}
		items = append(items, p)
	}
	if len(revisions) > 0 {
		for _, l := range lessonsOf(revisions[len(revisions)-1:])[0] { // in the order of the course
			if _, ok := old[l.ItemID]; ok {
				gone = append(gone, warning{"/manifest/items", fmt.Sprintf("The lesson %s is no longer in the course. If it was only renamed, its new path has a new lesson now.", nameOf(l))})
			}
		}
	}
	return items, gone
}

func nameOf(l bundle.Lesson) string {
	if l.Title == "" {
		return l.ItemID
	}
	return fmt.Sprintf("%q (%s)", l.Title, l.ItemID)
}

// inUse says which lessons must stay.
func inUse(revisions []revision, ids []string) string {
	names := []string{}
	for _, id := range ids {
		name := id
		for _, r := range lessonsOf(revisions) {
			for _, l := range r {
				if l.ItemID == id {
					name = nameOf(l)
				}
			}
		}
		if len(names) == 5 {
			names = append(names, fmt.Sprintf("and %d more", len(ids)-5))
			break
		}
		names = append(names, name)
	}
	return "Learners have used lessons that are missing in this version: " + strings.Join(names, ", ") +
		`. Keep them, and set "hidden": true for those that nobody should see. If one was renamed, say so with "was".`
}
