// Package authz is the extension point for the permission check of
// api.md section 2. Code checks permissions on resources, never role names.
//
// The docs say the check runs in the database as a stored function,
// access_check(user, permission, scope_chain), behind one public interface in
// Core. That function is not in src/migrations yet (HANDOVER.md, "Pending in
// src/"), so there is no implementation here. The next step is a pgx-backed
// Checker that calls it, plus the migration that creates it.
package authz

import "context"

// ScopeType is one level of the scope hierarchy.
type ScopeType string

const (
	Platform ScopeType = "platform"
	Org      ScopeType = "org"
	Course   ScopeType = "course"
	Run      ScopeType = "run"
)

// Scope is one level. ID is empty for the platform scope.
type Scope struct {
	Type ScopeType
	ID   string
}

// Checker answers: does this User hold this permission on a resource whose
// scopes, from the most specific to the platform, are chain?
//
// For a Run the chain is [run, its course, its org, platform]. A grant counts
// when it is valid now, lies in the chain, and its role holds the permission.
type Checker interface {
	Allowed(ctx context.Context, userID, permission string, chain []Scope) (bool, error)
}
