package internalapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// maxSettingsRuns is how many Runs one call may name.
const maxSettingsRuns = 100

// runSettings is what decides who may find a Run's lessons. The names are
// those the indexer reads, and the columns of Core's run table.
type runSettings struct {
	RunID          string   `json:"run_id"`
	CourseID       string   `json:"course_id"`
	OrgID          string   `json:"org_id"`
	Status         string   `json:"status"`
	AccessMode     string   `json:"access_mode"`
	AccessAudience *string  `json:"access_audience"`
	StartsAt       ist.Time `json:"starts_at"`
	CurrentRev     *int     `json:"current_rev"`
	// Only with items=true. S3Prefix is the folder of the files in the content bucket.
	CourseTitle *string       `json:"course_title,omitempty"`
	S3Prefix    *string       `json:"s3_prefix,omitempty"`
	Items       *[]lessonGate `json:"items,omitempty"`
}

// lessonGate is one lesson: its flags and start time, and what the indexer needs to
// find its text. StartsAt is null when the schedule has none: the lesson then starts
// with the Run.
type lessonGate struct {
	ItemID   string       `json:"item_id"`
	Title    string       `json:"title"`
	Kind     string       `json:"kind"`
	Path     string       `json:"path"`
	Flags    access.Flags `json:"flags"`
	StartsAt ist.Time     `json:"starts_at"`
}

// RunSettings is GET /internal/runs/settings?ids=&items=true, for the indexer
// of search (A3 in pgdb issue 17): the access settings of several Runs at
// once. Every status is included, drafts and suspended Runs too, because
// search must learn that a Run is suspended. Without ids it returns all Runs.
// An id that Core does not have is left out. items=true adds the lessons of
// the current revision and where their files are, and needs ids. It returns no content.
func (h *Handlers) RunSettings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()

	var ids []string // nil is every Run
	if q.Has("ids") {
		for _, id := range strings.Split(q.Get("ids"), ",") {
			id = strings.TrimSpace(id)
			if !catalogue.IsUUID(id) {
				return web.InvalidField("?ids", "Run ids (UUID), separated by commas.")
			}
			ids = append(ids, id)
		}
		if len(ids) > maxSettingsRuns {
			return web.InvalidField("?ids", "At most 100 runs in one call.")
		}
	}
	var withItems bool
	switch q.Get("items") {
	case "", "false":
	case "true":
		withItems = true
	default:
		return web.InvalidField("?items", "true or false.")
	}
	if withItems && ids == nil {
		return web.InvalidField("?items", "items needs ids.")
	}

	// Search ignores an answer older than the one it has. The time is taken
	// before the Runs are read, so it never claims to be newer than they are.
	var checkedAt time.Time
	if err := h.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&checkedAt); err != nil {
		return err
	}
	rows, err := h.Pool.Query(ctx, `
		SELECT id::text, course_id::text, org_id::text, status, access_mode, access_audience, starts_at, current_rev,
		       CASE WHEN $2 THEN revisions -> (current_rev - 1) END,
		       CASE WHEN $2 THEN (SELECT c.title FROM course c WHERE c.id = run.course_id) END
		  FROM run
		 WHERE $1::uuid[] IS NULL OR id = ANY($1::uuid[])
		 ORDER BY id`, ids, withItems)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []runSettings{}
	for rows.Next() {
		var s runSettings
		var starts *time.Time
		var raw []byte
		if err := rows.Scan(&s.RunID, &s.CourseID, &s.OrgID, &s.Status, &s.AccessMode, &s.AccessAudience,
			&starts, &s.CurrentRev, &raw, &s.CourseTitle); err != nil {
			return err
		}
		s.StartsAt = ist.OfPtr(starts)
		if withItems {
			items := []lessonGate{}
			if raw != nil {
				rv, err := access.ParseRevision(raw)
				if err != nil {
					return err
				}
				prefix := catalogue.RevisionPrefix(s.RunID, *s.CurrentRev, rv.S3Prefix)
				s.S3Prefix = &prefix
				for _, it := range rv.Items {
					items = append(items, lessonGate{ItemID: it.ItemID, Title: it.Title, Kind: it.Kind, Path: it.Path, Flags: it.Flags, StartsAt: ist.OfPtr(it.StartsAt)})
				}
			}
			s.Items = &items
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{
		// Whole precision: ist.Time drops the fraction, and two answers of the
		// same second must keep their order.
		"checked_at": checkedAt.In(ist.Zone),
		"runs":       out,
	})
}
