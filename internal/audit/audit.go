// Package audit writes AuditEvents (commons docs/api.md section 1, Audit;
// section 3, AuditEvent). Every write creates one, in the same transaction
// as the change, carrying the actor, the object, the client IP and the
// request id.
package audit

import (
	"context"
	"encoding/json"

	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

// Event is one row of audit_event. Action and ObjectType must be values of
// the closed enums in api.md section 3; the database checks them too.
type Event struct {
	// Actor is the User who acted, or "" for a system action (null actor).
	Actor      string
	Action     string
	ObjectType string
	ObjectID   string
	OrgID      string
	RunID      string
	Detail     map[string]any
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Write inserts the event with q, which should be the transaction that
// makes the change.
func Write(ctx context.Context, q db.Q, e Event) error {
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `
		INSERT INTO audit_event
		  (actor_user_id, action, object_type, object_id, client_ip, request_id, detail, org_id, run_id)
		VALUES ($1, $2, $3, $4, $5::inet, $6, $7, $8, $9)`,
		nullable(e.Actor), e.Action, nullable(e.ObjectType), nullable(e.ObjectID),
		nullable(web.ClientIP(ctx)), nullable(web.RequestID(ctx)), b,
		nullable(e.OrgID), nullable(e.RunID))
	return err
}
