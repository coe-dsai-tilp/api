package roles

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

var grantSortKeys = map[string]web.SortKey{
	"valid_from": {Expr: "g.valid_from", Type: "timestamptz"},
	"created_at": {Expr: "g.created_at", Type: "timestamptz"},
}

const activeCond = "(g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to))"

// SearchGrants is POST /role-grants/search (api.md sections 1 and 5.2).
// Requires role.read at the scope asked for, else at platform.
func (h *Handlers) SearchGrants(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var body web.SearchBody
	if _, err := web.ReadBody(r, &body, true, web.MediaJSON); err != nil {
		return err
	}

	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	bad := func(field, msg string) error { return web.InvalidField("/filter/"+field, "%s", msg) }

	conds := []string{"true"}
	var scopeType string
	var scopeID *string
	names := make([]string, 0, len(body.Filter))
	for k := range body.Filter {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		v := body.Filter[k]
		switch k {
		case "user":
			ids, ok := web.EqOrIn(v)
			if !ok || slices.ContainsFunc(ids, func(id string) bool { return !catalogue.IsUUID(id) }) {
				return bad(k, `A User id, or {"in": [ids]}.`)
			}
			conds = append(conds, "g.user_id = ANY("+arg(ids)+"::uuid[])")
		case "role":
			roles, ok := web.EqOrIn(v)
			if !ok {
				return bad(k, `A role name, or {"in": [names]}.`)
			}
			conds = append(conds, "r.name = ANY("+arg(roles)+")")
		case "scope_type":
			if json.Unmarshal(v, &scopeType) != nil || !slices.Contains([]string{"platform", "org", "course", "run"}, scopeType) {
				return bad(k, "platform, org, course or run.")
			}
		case "scope_id":
			var s string
			if json.Unmarshal(v, &s) != nil || s == "" {
				return bad(k, "A scope id or short form.")
			}
			scopeID = &s
		case "active":
			var b *bool
			if json.Unmarshal(v, &b) != nil || b == nil {
				return bad(k, "true or false.")
			}
			if *b {
				conds = append(conds, activeCond)
			} else {
				conds = append(conds, "NOT "+activeCond)
			}
		case "valid_from", "valid_to":
			bounds, ok := web.TimeRange(v)
			if !ok {
				return bad(k, `A range such as {"gte": "2027-01-01T00:00:00+05:30"}, with offsets.`)
			}
			for _, b := range bounds {
				conds = append(conds, "g."+k+" "+b.Op+" "+arg(b.At))
			}
		default:
			return bad(k, "Not a filter field of this search.")
		}
	}

	// The short form in scope_id can only be read with its type.
	if scopeID != nil && scopeType == "" {
		return bad("scope_type", "Give scope_type with scope_id.")
	}
	chain := []authz.Scope{authz.Platform}
	if scopeID != nil {
		id, _, _, c, err := resolveScope(ctx, h.Pool, scopeType, scopeID)
		if err != nil {
			return err
		}
		chain = c
		if id != "" {
			conds = append(conds, "g.scope_id = "+arg(id)+"::uuid")
		}
	}
	if scopeType != "" {
		conds = append(conds, "g.scope_type = "+arg(scopeType))
	}
	ok, err := authz.Allowed(ctx, h.Pool, caller.ID, "role.read", chain)
	if err != nil {
		return err
	}
	if !ok {
		return web.Problem(web.Forbidden, "Not allowed to read role grants at this scope.")
	}

	keys, err := web.ParseSort(body.Sort, grantSortKeys, "-valid_from", "g.id::text")
	if err != nil {
		return err
	}
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	canon, _ := json.Marshal([]any{body.Filter, body.Sort})
	pg, err := h.Pager.ParseBody(body.Limit, body.Cursor, "role-grants-search|"+caller.ID+"|"+string(canon), max)
	if err != nil {
		return err
	}
	order, columns, after, err := web.Keyset(keys, pg.After, arg)
	if err != nil {
		return err
	}
	if after != "" {
		conds = append(conds, after)
	}
	rows, err := h.Pool.Query(ctx, `SELECT `+columns+` FROM role_grant g JOIN role r ON r.id = g.role_id WHERE `+
		strings.Join(conds, " AND ")+` ORDER BY `+order+` LIMIT `+arg(pg.Limit+1), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found [][]string // the key values; the last one is the grant id
	for rows.Next() {
		vals := make([]string, len(keys))
		dest := make([]any, len(keys))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		found = append(found, vals)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	page := web.Finish(h.Pager, pg, found, func(k []string) []string { return k })
	items := make([]grantJSON, 0, len(page.Items))
	for _, k := range page.Items {
		g, err := scanGrant(h.Pool.QueryRow(ctx, grantSelect+` WHERE g.id = $1`, k[len(k)-1]))
		if err != nil {
			return err
		}
		items = append(items, g)
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.List[grantJSON]{Items: items, NextCursor: page.NextCursor})
}
