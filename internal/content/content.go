// Package content serves reading a Run's content (commons docs/api.md
// section 5.6 and flow 3): the outline, item reads and single files. The
// decision is in package access. Gated files are served by the content
// host, never by this API: the API hands out a signed start URL.
package content

import (
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Handlers serves content reads.
type Handlers struct {
	Pool          *pgxpool.Pool
	PublicBaseURL string
	Signer        Signer
}

// ReadInfo is the read member (api.md section 3, ReadInfo).
type ReadInfo struct {
	Allowed       bool     `json:"allowed"`
	Via           string   `json:"via"`
	Href          *string  `json:"href"`
	ExpiresAt     ist.Time `json:"expires_at"`
	Reason        string   `json:"reason,omitempty"`
	AvailableFrom *string  `json:"available_from,omitempty"`
}

type outlineItem struct {
	ItemID   string       `json:"item_id"`
	Title    string       `json:"title"`
	Kind     string       `json:"kind"`
	Path     string       `json:"path"`
	Flags    outlineFlags `json:"flags"`
	StartsAt ist.Time     `json:"starts_at"`
	EndsAt   ist.Time     `json:"ends_at"`
	Read     ReadInfo     `json:"read"`
}

// outlineFlags shows hidden only to staff, who also see hidden items
// _(assumed)_.
type outlineFlags struct {
	Teaser  bool  `json:"teaser"`
	Preview bool  `json:"preview"`
	Hidden  *bool `json:"hidden,omitempty"`
}

type itemRead struct {
	ItemID string   `json:"item_id"`
	Read   ReadInfo `json:"read"`
}

type signedURL struct {
	URL       string   `json:"url"`
	ExpiresAt ist.Time `json:"expires_at"`
}

func callerID(r *http.Request) string {
	if c := auth.Caller(r.Context()); c != nil {
		return c.User.ID
	}
	return ""
}

func cache(w http.ResponseWriter, r *http.Request) {
	if callerID(r) == "" {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Add("Vary", "Authorization")
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
}

// entry is the file to open of an item: itself, or the index.html of a folder, which
// package bundle asks for (api.md section 3, Outline item).
func entry(p string) string {
	if strings.HasSuffix(p, "/") {
		return p + "index.html"
	}
	return p
}

// publicURL is the stable CDN address of a public file of the revision.
func (h *Handlers) publicURL(ru *catalogue.Run, rv *access.Revision, p string) string {
	return strings.TrimRight(h.PublicBaseURL, "/") + "/" + catalogue.PublicPrefix(ru.ID, rv.RevNo, rv.S3Prefix) + uploads.EscapeKey(strings.TrimLeft(p, "/"))
}

func strPtr(s string) *string { return &s }

// readInfo builds the read member for the outline. A gated item links to
// the API item URL; the start URL is made only on an item read.
func (h *Handlers) readInfo(d access.Decision, ru *catalogue.Run, rv *access.Revision, it *access.Item) ReadInfo {
	switch d.Via {
	case access.Public:
		return ReadInfo{Allowed: true, Via: "public", Href: strPtr(h.publicURL(ru, rv, entry(it.Path)))}
	case access.Gated:
		return ReadInfo{Allowed: true, Via: "gated", Href: strPtr("/api/v1/runs/" + ru.Short() + "/items/" + it.ItemID)}
	}
	ri := ReadInfo{Allowed: false, Via: "none", Reason: d.ReasonName()}
	if d.AvailableFrom != nil {
		ri.AvailableFrom = strPtr(ist.Format(*d.AvailableFrom))
	}
	return ri
}

// load finds the visible Run, its current revision and the caller.
func (h *Handlers) load(r *http.Request) (*catalogue.Run, *access.Revision, access.Caller, error) {
	ctx := r.Context()
	ru, err := catalogue.VisibleRun(ctx, h.Pool, callerID(r), r.PathValue("run"), false)
	if err != nil {
		return nil, nil, access.Caller{}, err
	}
	rv, err := access.CurrentRevision(ctx, h.Pool, ru)
	if err != nil {
		return nil, nil, access.Caller{}, err
	}
	c, err := access.CallerFor(ctx, h.Pool, callerID(r), ru)
	return ru, rv, c, err
}

// Outline is GET /runs/{run}/items: the items of the current revision, with
// read per item. Hidden items are left out, except for staff. Not paged.
func (h *Handlers) Outline(w http.ResponseWriter, r *http.Request) error {
	ru, rv, c, err := h.load(r)
	if err != nil {
		return err
	}
	out := []outlineItem{}
	if rv != nil {
		now := time.Now()
		for i := range rv.Items {
			it := &rv.Items[i]
			d := access.Decide(c, ru, it, now)
			if !d.Found {
				continue
			}
			oi := outlineItem{
				ItemID: it.ItemID, Title: it.Title, Kind: it.Kind, Path: it.Path,
				Flags:    outlineFlags{Teaser: it.Flags.Teaser, Preview: it.Flags.Preview},
				StartsAt: ist.OfPtr(it.StartsAt), EndsAt: ist.OfPtr(it.EndsAt),
				Read: h.readInfo(d, ru, rv, it),
			}
			if c.Staff {
				hidden := it.Flags.Hidden
				oi.Flags.Hidden = &hidden
			}
			out = append(out, oi)
		}
	}
	cache(w, r)
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// resolve applies the decision to one item, or returns its problem.
func (h *Handlers) resolve(r *http.Request) (*catalogue.Run, *access.Revision, *access.Item, access.Decision, error) {
	ru, rv, c, err := h.load(r)
	if err != nil {
		return nil, nil, nil, access.Decision{}, err
	}
	it := rv.Find(r.PathValue("item_id"))
	d := access.Decide(c, ru, it, time.Now())
	if p := d.Problem(); p != nil {
		return nil, nil, nil, d, p
	}
	return ru, rv, it, d, nil
}

// Item is GET /runs/{run}/items/{item_id}. A public item is 200 JSON with
// the CDN URL, whatever the Accept header. A gated item is 302 to a start
// URL on the content host, or 200 JSON with Accept: application/json.
func (h *Handlers) Item(w http.ResponseWriter, r *http.Request) error {
	ru, rv, it, d, err := h.resolve(r)
	if err != nil {
		return err
	}
	if d.Via == access.Public {
		cache(w, r)
		return web.WriteJSON(w, http.StatusOK, itemRead{ItemID: it.ItemID,
			Read: ReadInfo{Allowed: true, Via: "public", Href: strPtr(h.publicURL(ru, rv, entry(it.Path)))}})
	}
	href, exp := h.Signer.StartURL(Start{User: callerID(r), Run: ru.ID, RevNo: rv.RevNo, ItemID: it.ItemID, Path: entry(it.Path)}, time.Now())
	w.Header().Set("Cache-Control", "private, no-store")
	if !wantsJSON(r) {
		http.Redirect(w, r, href, http.StatusFound)
		return nil
	}
	return web.WriteJSON(w, http.StatusOK, itemRead{ItemID: it.ItemID,
		Read: ReadInfo{Allowed: true, Via: "gated", Href: &href, ExpiresAt: ist.Of(exp)}})
}

// cleanPath checks a path inside an item: relative, no . or .. segments,
// no backslashes. "" if it is not acceptable.
func cleanPath(p string) string {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return ""
		}
	}
	c := path.Clean(p)
	if c != strings.TrimSuffix(p, "/") {
		return ""
	}
	return c
}

// File is GET /runs/{run}/items/{item_id}/files?path=: one file of a
// multi-file item. 302 to its address, or a SignedUrl as JSON. path must
// stay inside the item, or 404. A public file's URL does not expire;
// expires_at is then set to a day ahead _(assumed)_, as SignedUrl requires one.
func (h *Handlers) File(w http.ResponseWriter, r *http.Request) error {
	rel := cleanPath(r.URL.Query().Get("path"))
	if rel == "" {
		return web.Problem(web.NotFound, "No such file in this item.")
	}
	ru, rv, it, d, err := h.resolve(r)
	if err != nil {
		return err
	}
	full := strings.TrimSuffix(it.Path, "/")
	if full != "" {
		full += "/"
	}
	full += rel

	var url string
	var exp time.Time
	if d.Via == access.Public {
		url, exp = h.publicURL(ru, rv, full), time.Now().Add(24*time.Hour)
		cache(w, r)
	} else {
		url, exp = h.Signer.StartURL(Start{User: callerID(r), Run: ru.ID, RevNo: rv.RevNo, ItemID: it.ItemID, Path: full}, time.Now())
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if !wantsJSON(r) {
		http.Redirect(w, r, url, http.StatusFound)
		return nil
	}
	return web.WriteJSON(w, http.StatusOK, signedURL{URL: url, ExpiresAt: ist.Of(exp)})
}
