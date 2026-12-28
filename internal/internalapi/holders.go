package internalapi

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// PermissionHolders is GET /internal/permission-holders?permission=&run=&course=&org=,
// for the worker of the forum: the ids of the active Users who hold this permission
// there or on the platform, so that it can tell them about a new report or grievance.
// Run, course and org are ids and each may be left out. A grant covers its own scope
// only, so the forum names all it has, as Core gave them in RunScope. Core's
// forum_permission_holders decides which permissions may be asked for.
func (h *Handlers) PermissionHolders(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	permission := q.Get("permission")
	if !permissionPattern.MatchString(permission) {
		return web.InvalidField("?permission", "One permission name, such as report.handle.")
	}
	var scope [3]*string // nil is no such level
	for i, name := range []string{"run", "course", "org"} {
		if id := q.Get(name); catalogue.IsUUID(id) {
			scope[i] = &id
		} else if q.Has(name) {
			return web.InvalidField("?"+name, "An id (UUID).")
		}
	}
	rows, err := h.Pool.Query(ctx, `SELECT user_id::text FROM forum_permission_holders($1, $2::uuid, $3::uuid, $4::uuid)`,
		permission, scope[0], scope[1], scope[2])
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if msg, _, ok := db.Raised(err); ok && msg == "permission-not-allowed" {
		return web.InvalidField("?permission", "The holders of this permission cannot be listed.")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"users": users})
}
