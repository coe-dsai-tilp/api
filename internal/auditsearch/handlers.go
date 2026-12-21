package auditsearch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct {
	Pool  *pgxpool.Pool
	Pager *web.Pager
}
type auditUser struct {
	ID string `json:"id"`
}
type auditOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type auditRun struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Name  string `json:"name"`
}
type objectRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}
type EventJSON struct {
	ID         string          `json:"id"`
	OccurredAt ist.Time        `json:"occurred_at"`
	Actor      *auditUser      `json:"actor"`
	Action     string          `json:"action"`
	Object     *objectRef      `json:"object"`
	Org        *auditOrg       `json:"org"`
	Run        *auditRun       `json:"run"`
	ClientIP   *string         `json:"client_ip"`
	RequestID  *string         `json:"request_id"`
	Detail     json.RawMessage `json:"detail"`
	at         time.Time
}

type filters struct {
	Actor      string            `json:"actor"`
	Action     string            `json:"action"`
	ObjectType string            `json:"object_type"`
	ObjectID   string            `json:"object_id"`
	Org        string            `json:"org"`
	Run        string            `json:"run"`
	From       string            `json:"from"`
	To         string            `json:"to"`
	OccurredAt map[string]string `json:"occurred_at"`
}

func (h *Handlers) List(w http.ResponseWriter, r *http.Request) error {
	f := filters{Actor: r.URL.Query().Get("actor"), Action: r.URL.Query().Get("action"), ObjectID: r.URL.Query().Get("object_id"), From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to")}
	return h.search(w, r, f)
}
func (h *Handlers) Search(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Filter filters `json:"filter"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	return h.search(w, r, req.Filter)
}

func (h *Handlers) search(w http.ResponseWriter, r *http.Request, f filters) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	bind := fmt.Sprintf("audit-events|%s|%v", caller.ID, f)
	pg, err := h.Pager.Parse(r, bind, max)
	if err != nil {
		return err
	}
	where := ` WHERE ((e.run_id IS NOT NULL AND access_check($1,'audit.read',ARRAY['run','course','org','platform'],ARRAY[e.run_id,ru.course_id,e.org_id,NULL]::uuid[])) OR (e.run_id IS NULL AND e.org_id IS NOT NULL AND access_check($1,'audit.read',ARRAY['org','platform'],ARRAY[e.org_id,NULL]::uuid[])) OR (e.run_id IS NULL AND e.org_id IS NULL AND access_check($1,'audit.read',ARRAY['platform'],ARRAY[NULL]::uuid[])))`
	args := []any{caller.ID}
	add := func(sql string, v any) { args = append(args, v); where += fmt.Sprintf(" AND "+sql+"$%d", len(args)) }
	if f.Actor != "" {
		add("e.actor_user_id::text=", f.Actor)
	}
	if f.Action != "" {
		add("e.action=", f.Action)
	}
	if f.ObjectType != "" {
		add("e.object_type=", f.ObjectType)
	}
	if f.ObjectID != "" {
		add("e.object_id::text=", f.ObjectID)
	}
	if f.Org != "" {
		add("e.org_id::text=", f.Org)
	}
	if f.Run != "" {
		add("e.run_id::text=", f.Run)
	}
	from, to := f.From, f.To
	if f.OccurredAt != nil {
		if x := f.OccurredAt["gte"]; x != "" {
			from = x
		}
		if x := f.OccurredAt["lt"]; x != "" {
			to = x
		}
	}
	if from != "" {
		t, err := ist.Parse(from)
		if err != nil {
			return web.InvalidField("/filter/occurred_at/gte", "Send an ISO 8601 time with an explicit offset.")
		}
		add("e.occurred_at>=", t)
	}
	if to != "" {
		t, err := ist.Parse(to)
		if err != nil {
			return web.InvalidField("/filter/occurred_at/lt", "Send an ISO 8601 time with an explicit offset.")
		}
		add("e.occurred_at<", t)
	}
	if pg.After != nil {
		t, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, t, pg.After[1])
		where += fmt.Sprintf(" AND (e.occurred_at,e.id::text)<($%d,$%d)", len(args)-1, len(args))
	}
	args = append(args, pg.Limit+1)
	lim := len(args)
	query := `SELECT e.id,e.occurred_at,e.actor_user_id,e.action,e.object_type,e.object_id,e.org_id,o.name,e.run_id,c.code,ru.code,ru.name,e.client_ip::text,e.request_id,e.detail FROM audit_event e LEFT JOIN run ru ON ru.id=e.run_id LEFT JOIN course c ON c.id=ru.course_id LEFT JOIN org o ON o.id=e.org_id` + where + fmt.Sprintf(" ORDER BY e.occurred_at DESC,e.id::text DESC LIMIT $%d", lim)
	rows, err := h.Pool.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := []EventJSON{}
	for rows.Next() {
		var e EventJSON
		var actor, otype, oid, orgID, orgName, runID, cc, rc, runName, ip, rid *string
		if err := rows.Scan(&e.ID, &e.at, &actor, &e.Action, &otype, &oid, &orgID, &orgName, &runID, &cc, &rc, &runName, &ip, &rid, &e.Detail); err != nil {
			return err
		}
		e.OccurredAt = ist.Of(e.at)
		if actor != nil {
			e.Actor = &auditUser{ID: *actor}
		}
		if otype != nil && oid != nil {
			e.Object = &objectRef{Type: *otype, ID: *oid}
		}
		if orgID != nil {
			e.Org = &auditOrg{ID: *orgID, Name: *orgName}
		}
		if runID != nil {
			e.Run = &auditRun{ID: *runID, Short: *cc + "-" + *rc, Name: *runName}
		}
		e.ClientIP, e.RequestID = ip, rid
		items = append(items, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Audit searches themselves are recorded with only the supplied filters.
	detail := map[string]any{"filters": f}
	if err := audit.Write(ctx, h.Pool, audit.Event{Actor: caller.ID, Action: "audit.search", Detail: detail}); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, items, func(e EventJSON) []string { return []string{e.at.Format(time.RFC3339Nano), e.ID} }))
}
