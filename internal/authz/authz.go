// Package authz is Core's one interface for permission checks
// (commons docs/api.md section 2, The permission check; services-split.md
// section 1). Code checks a permission on a resource, never a role name. The
// check itself is the stored function access_check().
package authz

import (
	"context"
	"encoding/json"

	"github.com/coe-dsai-tilp/api/internal/db"
)

// Scope is one level of the scope hierarchy. ID is "" for the platform.
type Scope struct {
	Type string
	ID   string
}

// Platform is the top of every chain.
var Platform = Scope{Type: "platform"}

// RunChain is [run, its course, its org, platform].
func RunChain(runID, courseID, orgID string) []Scope {
	return []Scope{{"run", runID}, {"course", courseID}, {"org", orgID}, Platform}
}

// CourseChain is [course, its org, platform].
func CourseChain(courseID, orgID string) []Scope {
	return []Scope{{"course", courseID}, {"org", orgID}, Platform}
}

// OrgChain is [org, platform].
func OrgChain(orgID string) []Scope {
	return []Scope{{"org", orgID}, Platform}
}

// Allowed reports whether the User holds the permission at any scope of the
// chain, through a grant valid now. An empty userID (anonymous) holds none.
// Core's access_check() (pgdb src/core) takes the chain as one jsonb array,
// refuses a User who is not active, and always counts a platform grant.
func Allowed(ctx context.Context, q db.Q, userID, permission string, chain []Scope) (bool, error) {
	if userID == "" {
		return false, nil
	}
	c, err := chainJSON(chain)
	if err != nil {
		return false, err
	}
	var ok bool
	err = q.QueryRow(ctx, `SELECT access_check($1, $2, $3::jsonb)`,
		userID, permission, c).Scan(&ok)
	return ok, err
}

// chainJSON renders a chain as access_check() reads it:
// [{"type":"run","id":"..."},...,{"type":"platform"}].
func chainJSON(chain []Scope) (string, error) {
	type level struct {
		Type string `json:"type"`
		ID   string `json:"id,omitempty"`
	}
	out := make([]level, len(chain))
	for i, s := range chain {
		out[i] = level{s.Type, s.ID}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// RunChainSQL is the jsonb chain of a Run row, for access_check() inside SQL.
// The arguments are SQL expressions for the Run, Course and Org ids; a NULL id
// leaves that level out of the check.
func RunChainSQL(run, course, org string) string {
	return `jsonb_build_array(jsonb_build_object('type', 'run', 'id', ` + run + `), ` +
		`jsonb_build_object('type', 'course', 'id', ` + course + `), ` +
		`jsonb_build_object('type', 'org', 'id', ` + org + `), ` +
		`jsonb_build_object('type', 'platform'))`
}

// CourseChainSQL is the jsonb chain of a Course row; see RunChainSQL.
func CourseChainSQL(course, org string) string {
	return `jsonb_build_array(jsonb_build_object('type', 'course', 'id', ` + course + `), ` +
		`jsonb_build_object('type', 'org', 'id', ` + org + `), ` +
		`jsonb_build_object('type', 'platform'))`
}

// OrgChainSQL is the jsonb chain of an Org; see RunChainSQL.
func OrgChainSQL(org string) string {
	return `jsonb_build_array(jsonb_build_object('type', 'org', 'id', ` + org + `), ` +
		`jsonb_build_object('type', 'platform'))`
}

// AnyOf reports whether the User holds at least one of the permissions.
func AnyOf(ctx context.Context, q db.Q, userID string, permissions []string, chain []Scope) (bool, error) {
	for _, p := range permissions {
		ok, err := Allowed(ctx, q, userID, p, chain)
		if ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// QuestionBankWrite implements the course question-bank rule: qb.write may be
// granted on the Course/Org/platform chain or on any Run in that Course.
func QuestionBankWrite(ctx context.Context, q db.Q, userID, courseID, orgID string) (bool, error) {
	ok, err := Allowed(ctx, q, userID, "qb.write", CourseChain(courseID, orgID))
	if err != nil || ok {
		return ok, err
	}
	return QuestionBankReadAccess(ctx, q, userID, courseID, orgID, "qb.write")
}

// QuestionBankRead permits qb.write through a Run author grant, and run.write
// through the Course, Org, or platform chain.
func QuestionBankRead(ctx context.Context, q db.Q, userID, courseID, orgID string) (bool, error) {
	ok, err := QuestionBankWrite(ctx, q, userID, courseID, orgID)
	if err != nil || ok {
		return ok, err
	}
	return Allowed(ctx, q, userID, "run.write", CourseChain(courseID, orgID))
}

func QuestionBankReadAccess(ctx context.Context, q db.Q, userID, courseID, orgID, permission string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM run ru
		WHERE ru.course_id=$2 AND access_check($1,$3,
			`+RunChainSQL("ru.id", "ru.course_id", "ru.org_id")+`)
	)`, userID, courseID, permission).Scan(&ok)
	return ok, err
}
