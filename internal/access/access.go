// Package access implements the flow 3 read decision table.
package access

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
)

type Item struct {
	ID      string `json:"item_id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Teaser  bool   `json:"teaser"`
	Preview bool   `json:"preview"`
	Hidden  bool   `json:"hidden"`
}

type Decision struct {
	Allowed       bool
	Via           string
	Reason        string
	AvailableFrom *time.Time
	Revision      int
	Item          Item
	S3Prefix      string
}

// ResolveItem applies the decision table to a visible Run's current revision.
func ResolveItem(ctx context.Context, q db.Q, userID string, run *catalogue.Run, itemID string) (Decision, error) {
	var d Decision
	if run.CurrentRev == nil {
		d.Reason = "not-found"
		return d, nil
	}
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT revisions -> ($2-1) FROM run WHERE id=$1`, run.ID, *run.CurrentRev).Scan(&raw); err != nil {
		return d, err
	}
	var revision struct {
		ItemIDs  []string `json:"item_ids"`
		Schedule map[string]struct {
			StartsAt *string `json:"starts_at"`
		} `json:"schedule"`
		Manifest json.RawMessage `json:"manifest"`
		S3Prefix string          `json:"s3_prefix"`
		RevNo    int             `json:"rev_no"`
	}
	if err := json.Unmarshal(raw, &revision); err != nil {
		return d, err
	}
	d.Revision = revision.RevNo
	d.S3Prefix = revision.S3Prefix
	found := false
	for _, id := range revision.ItemIDs {
		if id == itemID {
			found = true
			break
		}
	}
	if !found {
		d.Reason = "not-found"
		return d, nil
	}
	manifestItems := ItemsFromManifest(revision.Manifest)
	for _, item := range manifestItems {
		if item.ID == itemID {
			d.Item = item
			break
		}
	}
	chain := run.Chain()
	writer, err := authz.AnyOf(ctx, q, userID, []string{"run.write", "run.approve"}, chain)
	if err != nil {
		return d, err
	}
	if writer {
		d.Allowed, d.Via = true, "gated"
		return d, nil
	}
	if d.Item.Hidden {
		d.Reason = "not-found"
		return d, nil
	}
	if d.Item.Teaser {
		d.Allowed, d.Via = true, "public"
		return d, nil
	}
	var starts *time.Time
	if sch, ok := revision.Schedule[itemID]; ok && sch.StartsAt != nil {
		t, err := time.Parse(time.RFC3339, *sch.StartsAt)
		if err != nil {
			return d, err
		}
		t = t.In(time.FixedZone("IST", 19800))
		starts = &t
	}
	check := func(permission string) (bool, error) { return authz.Allowed(ctx, q, userID, permission, chain) }
	if ok, err := check("content.read_enrolled"); err != nil {
		return d, err
	} else if ok {
		if starts != nil && time.Now().Before(*starts) {
			d.Reason = "not-yet-available"
			d.AvailableFrom = starts
			return d, nil
		}
		d.Allowed, d.Via = true, "gated"
		return d, nil
	}
	if run.AccessMode == "open" && run.AccessAudience != nil && *run.AccessAudience == "all" {
		d.Allowed, d.Via = true, "public"
		return d, nil
	}
	if run.AccessMode == "preview" && run.AccessAudience != nil && *run.AccessAudience == "all" && d.Item.Preview {
		d.Allowed, d.Via = true, "public"
		return d, nil
	}
	if run.AccessAudience != nil && *run.AccessAudience == "run_auditor" {
		permission := ""
		if run.AccessMode == "open" {
			permission = "content.read"
		}
		if run.AccessMode == "preview" && d.Item.Preview {
			permission = "preview.read"
		}
		if permission != "" {
			ok, err := check(permission)
			if err != nil {
				return d, err
			}
			if ok {
				if starts != nil && time.Now().Before(*starts) {
					d.Reason = "not-yet-available"
					d.AvailableFrom = starts
					return d, nil
				}
				d.Allowed, d.Via = true, "gated"
				return d, nil
			}
			if userID == "" {
				d.Reason = "sign-in-required"
				return d, nil
			}
		}
	}
	if userID == "" {
		d.Reason = "sign-in-required"
	} else {
		d.Reason = "enrolment-required"
	}
	return d, nil
}

// CanReadItem is the shared authorization helper used by progress and content.
func CanReadItem(ctx context.Context, q db.Q, userID string, run *catalogue.Run, itemID string) (bool, string, error) {
	d, err := ResolveItem(ctx, q, userID, run, itemID)
	return d.Allowed, d.Reason, err
}

// ItemsFromManifest extracts manifest items while tolerating nested module shapes.
func ItemsFromManifest(raw json.RawMessage) []Item {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return nil
	}
	out := []Item{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, child := range x {
				walk(child)
			}
		case map[string]any:
			id, _ := x["item_id"].(string)
			if id == "" {
				id, _ = x["id"].(string)
			}
			if id != "" && (strings.Contains(id, "-") || x["kind"] != nil) {
				it := Item{ID: id}
				it.Title, _ = x["title"].(string)
				it.Kind, _ = x["kind"].(string)
				it.Path, _ = x["path"].(string)
				it.Hidden, _ = x["hidden"].(bool)
				if flags, ok := x["flags"].(map[string]any); ok {
					if v, ok := flags["hidden"].(bool); ok {
						it.Hidden = it.Hidden || v
					}
					it.Teaser, _ = flags["teaser"].(bool)
					it.Preview, _ = flags["preview"].(bool)
				} else {
					it.Teaser, _ = x["teaser"].(bool)
					it.Preview, _ = x["preview"].(bool)
				}
				out = append(out, it)
			}
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(root)
	return out
}
