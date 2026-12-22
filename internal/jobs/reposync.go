package jobs

import (
	"context"

	"github.com/coe-dsai-tilp/api/internal/db"
)

// repo.sync_access (api.md, Forge). The API queues it when who may use a
// Run's repository changes. The params only name what to resync: the worker
// reads the grants and statuses as they are then, so a late or repeated Job
// does no harm _(assumed: commons gives no params)_.

// SyncRepoGrant queues it when a grant of role to user is made or ended, if
// the role gives run.write or repo.read. A grant at Run scope also names the
// Run on the Job.
func SyncRepoGrant(ctx context.Context, q db.Q, actor, user, role, scopeType, scopeID string) error {
	var relevant bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role
		WHERE name = $1 AND permissions ?| ARRAY['run.write', 'repo.read'])`, role).Scan(&relevant); err != nil || !relevant {
		return err
	}
	scope := map[string]any{"type": scopeType}
	n := New{Kind: RepoSyncAccess, CreatedBy: actor, Params: map[string]any{"user": user, "scope": scope}}
	if scopeID != "" {
		scope["id"] = scopeID
		if scopeType == "run" {
			n.RunID = scopeID
		}
	}
	_, err := Insert(ctx, q, n)
	return err
}

// SyncRepoUser queues it when a User is suspended or unsuspended.
func SyncRepoUser(ctx context.Context, q db.Q, actor, user string) error {
	_, err := Insert(ctx, q, New{Kind: RepoSyncAccess, CreatedBy: actor, Params: map[string]any{"user": user}})
	return err
}

// SyncRepoRun queues it when a Run becomes closed or archived, which makes
// its repository read-only, or stops being so.
func SyncRepoRun(ctx context.Context, q db.Q, actor, runID, from, to string) error {
	readOnly := func(status string) bool { return status == "closed" || status == "archived" }
	if readOnly(from) == readOnly(to) {
		return nil
	}
	_, err := Insert(ctx, q, New{Kind: RepoSyncAccess, CreatedBy: actor, RunID: runID, Params: map[string]any{"run": runID}})
	return err
}
