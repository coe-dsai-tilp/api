// Package internalapi serves authenticated service-to-service endpoints.
package internalapi

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/content"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct {
	Pool               *pgxpool.Pool
	Tokens             map[string]string
	ContentTokenSecret []byte
}

func (h *Handlers) Service(name string, next web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		want := h.Tokens[name]
		if want == "" || got == "" || len(got) != len(want) || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			return web.Problem(web.Unauthenticated, "A valid service credential is required.")
		}
		return next(w, r)
	}
}

// Permissions lists the caller's active grants for the requested permission names.
func (h *Handlers) Permissions(w http.ResponseWriter, r *http.Request) error {
	p := auth.Caller(r.Context())
	if p == nil {
		return web.Problem(web.Unauthenticated, "Sign in to use this call.")
	}
	names := strings.Split(r.URL.Query().Get("names"), ",")
	if len(names) == 1 && names[0] == "" {
		return web.InvalidField("?names", "Provide one or more comma-separated permission names.")
	}
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
		if names[i] == "" {
			return web.InvalidField("?names", "Permission names cannot be empty.")
		}
	}
	rows, err := h.Pool.Query(r.Context(), `SELECT DISTINCT p.permission, g.scope_type, g.scope_id::text
		FROM role_grant g JOIN role ro ON ro.id=g.role_id
		CROSS JOIN LATERAL (
		  SELECT permission FROM jsonb_object_keys(CASE WHEN jsonb_typeof(ro.permissions)='object' THEN ro.permissions ELSE '{}'::jsonb END) AS keys(permission)
		  UNION
		  SELECT permission FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(ro.permissions)='array' THEN ro.permissions ELSE '[]'::jsonb END) AS entries(permission)
		) p
		WHERE g.user_id=$1 AND g.valid_from<=now() AND (g.valid_to IS NULL OR now()<g.valid_to) AND p.permission=ANY($2::text[])
		ORDER BY p.permission,g.scope_type,g.scope_id::text`, p.User.ID, names)
	if err != nil {
		return err
	}
	defer rows.Close()
	type scope struct {
		Type string  `json:"type"`
		ID   *string `json:"id"`
	}
	result := map[string][]scope{}
	for rows.Next() {
		var name, typ string
		var id *string
		if err := rows.Scan(&name, &typ, &id); err != nil {
			return err
		}
		result[name] = append(result[name], scope{typ, id})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range names {
		if _, ok := result[name]; !ok {
			result[name] = []scope{}
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"permissions": result})
}

func (h *Handlers) RunScope(w http.ResponseWriter, r *http.Request) error {
	run, err := catalogue.FindRun(r.Context(), h.Pool, r.PathValue("run"), false)
	if err != nil {
		return web.Problem(web.NotFound, "No such run.")
	}
	return web.WriteJSON(w, http.StatusOK, map[string]any{"org_id": run.OrgID, "course_id": run.CourseID, "run_id": run.ID, "short": run.Short(), "name": run.Name})
}

// Notice creates the Core notice consumed by Forum. The recipient is explicit;
// the service token identifies Forum.
func (h *Handlers) Notice(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		UserID string `json:"user_id"`
		Text   string `json:"text"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.UserID == "" || req.Text == "" {
		return web.InvalidField("/user_id", "user_id and text are required.")
	}
	var id string
	err := db.Tx(r.Context(), h.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO notice(user_id,kind,text) VALUES($1,'forum',$2) RETURNING id::text`, req.UserID, req.Text).Scan(&id); err != nil {
			return err
		}
		return audit.Write(r.Context(), tx, audit.Event{Action: "notice.create", ObjectType: "notice", ObjectID: id, Detail: map[string]any{"user_id": req.UserID, "kind": "forum"}})
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/notices/"+id)
	return web.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "kind": "forum"})
}

// GatedAuth verifies the signed start token then repeats flow 3 at request time.
func (h *Handlers) GatedAuth(w http.ResponseWriter, r *http.Request) error {
	token := r.URL.Query().Get("t")
	user, runID, revision, itemID, file, err := content.VerifyStartToken(token, h.ContentTokenSecret)
	if err != nil {
		return web.Problem(web.Unauthenticated, "The content token is invalid or expired.")
	}
	run, err := catalogue.FindRun(r.Context(), h.Pool, runID, false)
	if err != nil {
		return web.Problem(web.NotFound, "No such content.")
	}
	d, err := access.ResolveItem(r.Context(), h.Pool, user, run, itemID)
	if err != nil {
		return err
	}
	if !d.Allowed || d.Revision != revision {
		return web.Problem(web.Forbidden, "Access to this content is no longer available.")
	}
	return web.WriteJSON(w, http.StatusOK, map[string]any{"allowed": true, "s3_key": strings.TrimRight(d.S3Prefix, "/") + "/" + strings.TrimLeft(d.Item.Path+"/"+file, "/")})
}
