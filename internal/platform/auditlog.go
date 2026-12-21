package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// auditFilter is the filter of an audit search (api.md section 1, Search:
// actor, action (equality, in), object_type, object_id, org, run
// (equality), occurred_at (range)).
type auditFilter struct {
	Actor      []string
	Action     []string
	ObjectType string
	ObjectID   string
	Org        string
	Run        string
	From, To   *time.Time // gte, lt
	After      *time.Time // gt
	Until      *time.Time // lte
}

// canonical is the filter as a stable string, for cursor binding and the
// audit.search detail.
func (f auditFilter) canonical() map[string]any {
	m := map[string]any{}
	if len(f.Actor) > 0 {
		m["actor"] = f.Actor
	}
	if len(f.Action) > 0 {
		m["action"] = f.Action
	}
	if f.ObjectType != "" {
		m["object_type"] = f.ObjectType
	}
	if f.ObjectID != "" {
		m["object_id"] = f.ObjectID
	}
	if f.Org != "" {
		m["org"] = f.Org
	}
	if f.Run != "" {
		m["run"] = f.Run
	}
	r := map[string]string{}
	for k, t := range map[string]*time.Time{"gte": f.From, "lt": f.To, "gt": f.After, "lte": f.Until} {
		if t != nil {
			r[k] = ist.Format(*t)
		}
	}
	if len(r) > 0 {
		m["occurred_at"] = r
	}
	return m
}

var actionPattern = regexp.MustCompile(`^[a-z_]+\.[a-z_]+$`)

var objectTypes = map[string]bool{
	"user": true, "consent": true, "role_grant": true, "role": true, "org": true, "course": true,
	"run": true, "upload": true, "question_bank": true, "enrolment": true, "certificate": true, "setting": true,
}

// eqOrIn reads "value" or {"in": [values]}.
func eqOrIn(raw json.RawMessage) ([]string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}, true
	}
	var in struct {
		In []string `json:"in"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || len(in.In) == 0 || len(in.In) > 100 {
		return nil, false
	}
	return in.In, true
}

func parseFilter(raw map[string]json.RawMessage) (auditFilter, []web.FieldError) {
	var f auditFilter
	var errs []web.FieldError
	bad := func(k, m string) { errs = append(errs, web.FieldError{Pointer: "/filter/" + k, Message: m}) }
	str := func(k string, v json.RawMessage) (string, bool) {
		var s string
		if json.Unmarshal(v, &s) != nil {
			bad(k, "A string (equality only).")
			return "", false
		}
		return s, true
	}
	for k, v := range raw {
		switch k {
		case "actor":
			ids, ok := eqOrIn(v)
			if !ok {
				bad(k, `A User id, or {"in": [ids]}.`)
				continue
			}
			for _, id := range ids {
				if !catalogue.IsUUID(id) {
					bad(k, "User ids are UUIDs.")
				}
			}
			f.Actor = ids
		case "action":
			acts, ok := eqOrIn(v)
			if !ok {
				bad(k, `An action, or {"in": [actions]}.`)
				continue
			}
			for _, a := range acts {
				if !actionPattern.MatchString(a) {
					bad(k, "Actions look like noun.verb, for example run.approve.")
				}
			}
			f.Action = acts
		case "object_type":
			if s, ok := str(k, v); ok {
				if !objectTypes[s] {
					bad(k, "Not an audit object type.")
				}
				f.ObjectType = s
			}
		case "object_id", "org":
			if s, ok := str(k, v); ok {
				if !catalogue.IsUUID(s) {
					bad(k, "A UUID.")
				}
				if k == "org" {
					f.Org = s
				} else {
					f.ObjectID = s
				}
			}
		case "run":
			if s, ok := str(k, v); ok {
				f.Run = s // a UUID or ccc-rrr, resolved later
			}
		case "occurred_at":
			var rg map[string]ist.Time
			dec := json.NewDecoder(strings.NewReader(string(v)))
			if err := dec.Decode(&rg); err != nil || len(rg) == 0 {
				bad(k, `A range such as {"gte": "2027-01-01T00:00:00+05:30", "lt": "..."}, with offsets.`)
				continue
			}
			for op, t := range rg {
				tv := t.Time
				switch op {
				case "gte":
					f.From = &tv
				case "lt":
					f.To = &tv
				case "gt":
					f.After = &tv
				case "lte":
					f.Until = &tv
				default:
					bad(k, "Range operators are gte, gt, lte, lt.")
				}
			}
		default:
			bad(k, "Not a filter field of this search.")
		}
	}
	return f, errs
}

// auditScope is where the caller may read audit events.
type auditScope struct {
	platform bool
	orgs     []string
	courses  []string
	runs     []string
}

func (s auditScope) any() bool {
	return s.platform || len(s.orgs)+len(s.courses)+len(s.runs) > 0
}

// scopeOf lists the scopes of the caller's active grants holding
// audit.read. A log_auditor at Org or Run scope sees only events whose org
// or run falls inside the grant's scope; platform-level events (both null)
// only platform-scope holders see (api.md section 5.9). Course scope is
// read as the Runs of the Course _(assumed)_.
func scopeOf(ctx context.Context, q db.Q, userID string) (auditScope, error) {
	var s auditScope
	rows, err := q.Query(ctx, `
		SELECT g.scope_type, g.scope_id::text FROM role_grant g JOIN role r ON r.id = g.role_id
		 WHERE g.user_id = $1 AND r.permissions ? 'audit.read'
		   AND g.valid_from <= now() AND (g.valid_to IS NULL OR now() < g.valid_to)`, userID)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ string
		var id *string
		if err := rows.Scan(&typ, &id); err != nil {
			return s, err
		}
		switch {
		case typ == "platform":
			s.platform = true
		case id == nil:
		case typ == "org":
			s.orgs = append(s.orgs, *id)
		case typ == "course":
			s.courses = append(s.courses, *id)
		case typ == "run":
			s.runs = append(s.runs, *id)
		}
	}
	return s, rows.Err()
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

type auditObject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// eventJSON is the AuditEvent object (api.md section 3).
type eventJSON struct {
	ID         string          `json:"id"`
	OccurredAt ist.Time        `json:"occurred_at"`
	Actor      *userRef        `json:"actor"`
	Action     string          `json:"action"`
	Object     *auditObject    `json:"object"`
	Org        *auditOrg       `json:"org"`
	Run        *auditRun       `json:"run"`
	ClientIP   *string         `json:"client_ip"`
	RequestID  *string         `json:"request_id"`
	Detail     json.RawMessage `json:"detail"`

	occurredAt time.Time
}

// search runs one audit query and writes the page.
func (h *Handlers) search(w http.ResponseWriter, r *http.Request, endpoint string, f auditFilter, limit *int, cursor *string, fromBody bool) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	scope, err := scopeOf(ctx, h.Pool, caller.ID)
	if err != nil {
		return err
	}
	if !scope.any() {
		return web.Problem(web.Forbidden, "You may not read the audit log.")
	}

	// A run filter accepts a UUID or ccc-rrr; an unknown Run matches nothing.
	runID := ""
	if f.Run != "" {
		ru, err := catalogue.FindRun(ctx, h.Pool, f.Run, false)
		if err != nil && !db.NotFound(err) {
			return err
		}
		runID = "00000000-0000-0000-0000-000000000000"
		if err == nil {
			runID = ru.ID
		}
	}

	canon, _ := json.Marshal(f.canonical())
	bind := endpoint + "|" + caller.ID + "|" + string(canon)
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	var pg web.Page
	if fromBody {
		pg, err = h.Pager.ParseBody(limit, cursor, bind, max)
	} else {
		pg, err = h.Pager.Parse(r, bind, max)
	}
	if err != nil {
		return err
	}

	args := []any{pg.Limit + 1}
	where := []string{}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	if !scope.platform {
		where = append(where, "(e.org_id = ANY("+arg(nonNil(scope.orgs))+"::uuid[]) OR e.run_id = ANY("+arg(nonNil(scope.runs))+
			"::uuid[]) OR e.run_id IN (SELECT id FROM run WHERE course_id = ANY("+arg(nonNil(scope.courses))+"::uuid[])))")
	}
	if len(f.Actor) > 0 {
		where = append(where, "e.actor_user_id = ANY("+arg(f.Actor)+"::uuid[])")
	}
	if len(f.Action) > 0 {
		where = append(where, "e.action = ANY("+arg(f.Action)+")")
	}
	if f.ObjectType != "" {
		where = append(where, "e.object_type = "+arg(f.ObjectType))
	}
	if f.ObjectID != "" {
		where = append(where, "e.object_id = "+arg(f.ObjectID))
	}
	if f.Org != "" {
		where = append(where, "e.org_id = "+arg(f.Org))
	}
	if runID != "" {
		where = append(where, "e.run_id = "+arg(runID))
	}
	if f.From != nil {
		where = append(where, "e.occurred_at >= "+arg(*f.From))
	}
	if f.After != nil {
		where = append(where, "e.occurred_at > "+arg(*f.After))
	}
	if f.To != nil {
		where = append(where, "e.occurred_at < "+arg(*f.To))
	}
	if f.Until != nil {
		where = append(where, "e.occurred_at <= "+arg(*f.Until))
	}
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		where = append(where, "(e.occurred_at, e.id::text) < ("+arg(at)+", "+arg(pg.After[1])+")")
	}
	cond := "true"
	if len(where) > 0 {
		cond = strings.Join(where, " AND ")
	}
	rows, err := h.Pool.Query(ctx, `
		SELECT e.id, e.occurred_at, e.actor_user_id::text, e.action, e.object_type, e.object_id::text,
		       o.id::text, o.name, ru.id::text, c.code || '-' || ru.code, ru.name,
		       host(e.client_ip), e.request_id, e.detail
		  FROM audit_event e
		  LEFT JOIN org o ON o.id = e.org_id
		  LEFT JOIN run ru ON ru.id = e.run_id
		  LEFT JOIN course c ON c.id = ru.course_id
		 WHERE `+cond+`
		 ORDER BY e.occurred_at DESC, e.id::text DESC LIMIT $1`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var out []*eventJSON
	for rows.Next() {
		var e eventJSON
		var actor, objType, objID, orgID, orgName, runIDs, runShort, runName *string
		if err := rows.Scan(&e.ID, &e.occurredAt, &actor, &e.Action, &objType, &objID,
			&orgID, &orgName, &runIDs, &runShort, &runName, &e.ClientIP, &e.RequestID, &e.Detail); err != nil {
			return err
		}
		e.OccurredAt = ist.Of(e.occurredAt)
		if actor != nil {
			e.Actor = &userRef{ID: *actor}
		}
		if objType != nil && objID != nil {
			e.Object = &auditObject{Type: *objType, ID: *objID}
		}
		if orgID != nil {
			e.Org = &auditOrg{ID: *orgID, Name: *orgName}
		}
		if runIDs != nil {
			e.Run = &auditRun{ID: *runIDs, Short: *runShort, Name: *runName}
		}
		out = append(out, &e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	// The search itself is audited (api.md section 3, audit.search), with
	// org and run set when the search is limited to one, so scoped auditors
	// see it.
	ev := audit.Event{Actor: caller.ID, Action: "audit.search",
		Detail: map[string]any{"endpoint": endpoint, "filter": f.canonical()}}
	if f.Org != "" {
		var exists bool
		if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM org WHERE id = $1)`, f.Org).Scan(&exists); err != nil {
			return err
		}
		if exists {
			ev.OrgID = f.Org
		}
	}
	if runID != "" && runID != "00000000-0000-0000-0000-000000000000" {
		ev.RunID = runID
	}
	if err := audit.Write(ctx, h.Pool, ev); err != nil {
		return err
	}

	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, out, func(e *eventJSON) []string {
		return []string{e.occurredAt.Format(time.RFC3339Nano), e.ID}
	}))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

type searchBody struct {
	Filter map[string]json.RawMessage `json:"filter"`
	Sort   []string                   `json:"sort"`
	Limit  *int                       `json:"limit"`
	Cursor *string                    `json:"cursor"`
}

// SearchAudit is POST /audit-events/search. Sort is -occurred_at only.
func (h *Handlers) SearchAudit(w http.ResponseWriter, r *http.Request) error {
	var b searchBody
	if _, err := web.ReadBody(r, &b, true, web.MediaJSON); err != nil {
		return err
	}
	if len(b.Sort) > 1 || (len(b.Sort) == 1 && b.Sort[0] != "-occurred_at") {
		return web.InvalidField("/sort", `The only sort is ["-occurred_at"].`)
	}
	f, errs := parseFilter(b.Filter)
	if len(errs) > 0 {
		sort.Slice(errs, func(i, j int) bool { return errs[i].Pointer < errs[j].Pointer })
		return web.Invalid(errs...)
	}
	return h.search(w, r, "POST /audit-events/search", f, b.Limit, b.Cursor, true)
}

// ListAudit is GET /audit-events?actor=&action=&object_id=&from=&to=, the
// bot subset. from and to bound occurred_at (gte, lt).
func (h *Handlers) ListAudit(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var f auditFilter
	if a := q.Get("actor"); a != "" {
		if !catalogue.IsUUID(a) {
			return web.InvalidField("?actor", "A User id (UUID).")
		}
		f.Actor = []string{a}
	}
	if a := q.Get("action"); a != "" {
		if !actionPattern.MatchString(a) {
			return web.InvalidField("?action", "An action such as run.approve.")
		}
		f.Action = []string{a}
	}
	if o := q.Get("object_id"); o != "" {
		if !catalogue.IsUUID(o) {
			return web.InvalidField("?object_id", "A UUID.")
		}
		f.ObjectID = o
	}
	for _, p := range []struct {
		name string
		dst  **time.Time
	}{{"from", &f.From}, {"to", &f.To}} {
		if s := q.Get(p.name); s != "" {
			t, err := ist.Parse(s)
			if err != nil {
				return web.InvalidField("?"+p.name, "A timestamp with an offset, for example 2027-01-01T00:00:00+05:30.")
			}
			*p.dst = &t
		}
	}
	return h.search(w, r, "GET /audit-events", f, nil, nil, false)
}
