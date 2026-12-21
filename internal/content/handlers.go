package content

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct {
	Pool                    *pgxpool.Pool
	PublicBase, ContentHost string
	TokenSecret             []byte
}
type ReadInfo struct {
	Allowed       bool      `json:"allowed"`
	Via           string    `json:"via"`
	Href          *string   `json:"href"`
	ExpiresAt     *ist.Time `json:"expires_at"`
	Reason        string    `json:"reason,omitempty"`
	AvailableFrom *ist.Time `json:"available_from,omitempty"`
}
type Item struct {
	ItemID   string          `json:"item_id"`
	Title    string          `json:"title"`
	Kind     string          `json:"kind"`
	Path     string          `json:"path"`
	Flags    map[string]bool `json:"flags"`
	StartsAt *ist.Time       `json:"starts_at"`
	EndsAt   *ist.Time       `json:"ends_at"`
	Read     ReadInfo        `json:"read"`
}
type tokenClaims struct {
	User     string `json:"sub"`
	Run      string `json:"run"`
	Revision int    `json:"rev"`
	Item     string `json:"item"`
	Path     string `json:"path,omitempty"`
	Expires  int64  `json:"exp"`
}

// VerifyStartToken verifies the short-lived URL token used by the content host.
func VerifyStartToken(token string, secret []byte) (user, run string, revision int, item, file string, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || len(secret) < 32 {
		err = fmt.Errorf("invalid content token")
		return
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(parts[0]))
	sig, decodeErr := base64.RawURLEncoding.DecodeString(parts[1])
	if decodeErr != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		err = fmt.Errorf("invalid content token")
		return
	}
	payload, decodeErr := base64.RawURLEncoding.DecodeString(parts[0])
	if decodeErr != nil {
		err = fmt.Errorf("invalid content token")
		return
	}
	var claims tokenClaims
	if decodeErr = json.Unmarshal(payload, &claims); decodeErr != nil || claims.Expires < time.Now().Unix() || claims.Run == "" || claims.Item == "" {
		err = fmt.Errorf("invalid or expired content token")
		return
	}
	return claims.User, claims.Run, claims.Revision, claims.Item, claims.Path, nil
}

func callerID(r *http.Request) string {
	if p := auth.Caller(r.Context()); p != nil {
		return p.User.ID
	}
	return ""
}
func (h *Handlers) run(r *http.Request) (*catalogue.Run, error) {
	return catalogue.VisibleRun(r.Context(), h.Pool, callerID(r), r.PathValue("run"), false)
}
func (h *Handlers) outlineItem(ctx context.Context, user string, run *catalogue.Run, item access.Item) (Item, error) {
	d, err := access.ResolveItem(ctx, h.Pool, user, run, item.ID)
	if err != nil {
		return Item{}, err
	}
	var start, end *ist.Time
	var raw []byte
	err = h.Pool.QueryRow(ctx, `SELECT revisions -> ($2-1) FROM run WHERE id=$1`, run.ID, *run.CurrentRev).Scan(&raw)
	if err != nil {
		return Item{}, err
	}
	var rev struct {
		Schedule map[string]struct {
			Starts *string `json:"starts_at"`
			Ends   *string `json:"ends_at"`
		} `json:"schedule"`
	}
	_ = json.Unmarshal(raw, &rev)
	if s, ok := rev.Schedule[item.ID]; ok {
		if s.Starts != nil {
			if t, e := ist.Parse(*s.Starts); e == nil {
				x := ist.Of(t)
				start = &x
			}
		}
		if s.Ends != nil {
			if t, e := ist.Parse(*s.Ends); e == nil {
				x := ist.Of(t)
				end = &x
			}
		}
	}
	read := ReadInfo{Allowed: d.Allowed, Via: "none"}
	if d.Allowed {
		read.Via = d.Via
		if d.Via == "public" {
			href := h.publicItem(run, d.Revision, item.Path)
			read.Href = &href
		} else {
			href := "/api/v1/runs/" + run.Short() + "/items/" + item.ID
			read.Href = &href
		}
	} else {
		read.Reason = d.Reason
		if d.AvailableFrom != nil {
			x := ist.Of(*d.AvailableFrom)
			read.AvailableFrom = &x
		}
	}
	flags := map[string]bool{"teaser": item.Teaser, "preview": item.Preview}
	return Item{ItemID: item.ID, Title: item.Title, Kind: item.Kind, Path: item.Path, Flags: flags, StartsAt: start, EndsAt: end, Read: read}, nil
}
func (h *Handlers) publicItem(run *catalogue.Run, rev int, p string) string {
	base := strings.TrimRight(h.PublicBase, "/") + "/public/runs/" + run.ID + "/" + fmt.Sprint(rev) + "/"
	return base + strings.TrimLeft(p, "/")
}

func (h *Handlers) Outline(w http.ResponseWriter, r *http.Request) error {
	run, err := h.run(r)
	if err != nil {
		return err
	}
	out := []Item{}
	if run.CurrentRev != nil {
		var raw []byte
		if err := h.Pool.QueryRow(r.Context(), `SELECT revisions -> ($2-1) -> 'manifest' FROM run WHERE id=$1`, run.ID, *run.CurrentRev).Scan(&raw); err != nil {
			return err
		}
		for _, m := range access.ItemsFromManifest(raw) {
			item, err := h.outlineItem(r.Context(), callerID(r), run, m)
			if err != nil {
				return err
			}
			if item.Read.Reason == "not-found" {
				continue
			}
			out = append(out, item)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if callerID(r) == "" {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Add("Vary", "Authorization")
	}
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (h *Handlers) Item(w http.ResponseWriter, r *http.Request) error {
	run, err := h.run(r)
	if err != nil {
		return err
	}
	d, err := access.ResolveItem(r.Context(), h.Pool, callerID(r), run, r.PathValue("item_id"))
	if err != nil {
		return err
	}
	if err := refuse(d); err != nil {
		return err
	}
	out, err := h.outlineItem(r.Context(), callerID(r), run, d.Item)
	if err != nil {
		return err
	}
	if d.Via == "public" {
		w.Header().Set("Cache-Control", "public, max-age=60")
		return web.WriteJSON(w, http.StatusOK, out)
	}
	start, expires, err := h.startURL(callerID(r), run, d.Revision, d.Item.ID, "")
	if err != nil {
		return err
	}
	out.Read.Href = &start
	out.Read.ExpiresAt = &expires
	w.Header().Set("Cache-Control", "private, no-store")
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		return web.WriteJSON(w, http.StatusOK, out)
	}
	http.Redirect(w, r, start, http.StatusFound)
	return nil
}

func (h *Handlers) File(w http.ResponseWriter, r *http.Request) error {
	run, err := h.run(r)
	if err != nil {
		return err
	}
	itemID := r.PathValue("item_id")
	d, err := access.ResolveItem(r.Context(), h.Pool, callerID(r), run, itemID)
	if err != nil {
		return err
	}
	if err := refuse(d); err != nil {
		return err
	}
	file := r.URL.Query().Get("path")
	if file == "" || strings.Contains(file, "\\") || path.IsAbs(file) || path.Clean(file) == ".." || strings.HasPrefix(path.Clean(file), "../") {
		return web.Problem(web.NotFound, "No such content file.")
	}
	if d.Via == "public" {
		http.Redirect(w, r, h.publicItem(run, d.Revision, path.Join(d.Item.Path, file)), http.StatusFound)
		return nil
	}
	start, expires, err := h.startURL(callerID(r), run, d.Revision, itemID, file)
	if err != nil {
		return err
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		return web.WriteJSON(w, http.StatusOK, map[string]any{"url": start, "expires_at": expires})
	}
	http.Redirect(w, r, start, http.StatusFound)
	return nil
}

func (h *Handlers) startURL(user string, run *catalogue.Run, rev int, item, pathValue string) (string, ist.Time, error) {
	if h.ContentHost == "" || len(h.TokenSecret) < 32 {
		return "", ist.Time{}, fmt.Errorf("content host signing is not configured")
	}
	exp := time.Now().Add(30 * time.Second)
	claims, _ := json.Marshal(tokenClaims{User: user, Run: run.ID, Revision: rev, Item: item, Path: pathValue, Expires: exp.Unix()})
	payload := base64.RawURLEncoding.EncodeToString(claims)
	mac := hmac.New(sha256.New, h.TokenSecret)
	_, _ = mac.Write([]byte(payload))
	token := payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return h.ContentHost + "/g/start?t=" + token, ist.Of(exp), nil
}

func refuse(d access.Decision) error {
	if d.Allowed {
		return nil
	}
	switch d.Reason {
	case "not-found":
		return web.Problem(web.NotFound, "No such item.")
	case "not-yet-available":
		return web.Problem(web.NotYetAvailable, "This item is not available yet.").With("available_from", ist.Format(*d.AvailableFrom))
	case "sign-in-required":
		return web.Problem(web.SignInRequired, "Sign in to read this item.")
	default:
		return web.Problem(web.EnrolmentRequired, "An active learner enrolment is required to read this item.")
	}
}
