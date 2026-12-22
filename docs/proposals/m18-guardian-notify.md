# Proposal: Job kind `guardian.notify`

For: the migrations team (`commons/src/migrations`).
From: the Core API, audit finding M18.
Date: 2026-12-23. Spec read: `commons` at efb7e51.

Status: **proposed, not approved, nothing implemented.**

## Problem

api.md flow 4 says that for a minor, self-enrolment and a `learner` grant also
send the guardian a message naming the Run, after the transaction _(assumed)_.
api.md section 7 item 20 decides that the guardian is told. It is information,
not consent.

The guardian has no login. So a Notice cannot reach them, because `notice`
belongs to a User. data-model.md says their message goes by email from a
`noreply` address. That email path is not designed (audit finding C-09).

Today the API sends nothing. Self-enrolment writes a log line. The `learner`
grant path does not even do that. Nothing durable records that a message is
owed.

## Proposed change

Add `guardian.notify` to the `job_kind_check` constraint. No new table or
column.

## Suggested migration

One file. This is a suggestion. The team names and owns it.

`YYYYMMDDHHMMSS_job_kind_guardian_notify.sql`

```sql
-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE job DROP CONSTRAINT job_kind_check;
ALTER TABLE job ADD CONSTRAINT job_kind_check CHECK (kind IN (
  'revision.build', 'qb.build', 'run.purge', 'run.rebuild_public',
  'repo.create', 'repo.sync_access', 'run.status_move', 'certificate.issue',
  'user.erasure', 'system.identity_lock', 'notice.fanout',
  'guardian.notify'));

-- migrate:down
SET LOCAL lock_timeout = '5s';

ALTER TABLE job DROP CONSTRAINT job_kind_check;
ALTER TABLE job ADD CONSTRAINT job_kind_check CHECK (kind IN (
  'revision.build', 'qb.build', 'run.purge', 'run.rebuild_public',
  'repo.create', 'repo.sync_access', 'run.status_move', 'certificate.issue',
  'user.erasure', 'system.identity_lock', 'notice.fanout'));
```

**`notice.fanout` must be in the list.** The `commons` constraint does not have
it today. The API adds it in its own stop-gap file,
`db/migrations/20261221000400_api_audit_and_job_kinds.sql`. A later `commons`
file without it would remove it again, or fail if such Jobs exist.

The down block fails if `guardian.notify` Jobs exist. Down blocks are for
development only.

conduct-migrations.md asks for `NOT VALID` on large tables. `job` stays small,
because `cleanup_expired()` removes finished Jobs after 30 days _(assumed
small enough)_.

Commit `src/schema.sql` with it and run `src/migrations/tests/run.sh`. Neither
has been done, and the SQL has not been run.

## The Job

| Column | Value |
|--------|-------|
| `kind` | `guardian.notify` |
| `run_id` | The Run |
| `created_by` | The User who made the call _(assumed)_ |
| `params` | `{"enrolment_id": "…"}` |

The params hold no personal data. No email, no name. The worker reads
`guardian_email`, the learner and the Run when it sends.

## When the API would queue it

In the same transaction as the Enrolment, so it cannot be lost. The email is
sent later, which keeps "after the transaction".

| Path | Queue when |
|------|------------|
| Self-enrolment | The User is a minor |
| `learner` grant through `POST /role-grants` | The User who gets the grant is a minor |

Once per Enrolment _(assumed)_. See the open question on reactivation.

## What the worker still needs

- An email path. None is designed (C-09).
- A `noreply` sender address, and a message text.
- To send nothing if `guardian_email` is empty, for example after erasure.
- To decide what a retry does, so one guardian does not get two emails.

Until a worker exists, these Jobs stay `queued`.

## Suggested api.md wording

A row in the Job kinds table:

> | `guardian.notify` | Enrolment of a minor, by self-enrolment or a `learner`
> grant | none _(assumed)_ |

In flow 4, under Minors:

> Both paths queue a `guardian.notify` Job with the Enrolment id. The worker
> sends the email.

## Audit

The enrolment already writes `enrolment.create` or `enrolment.reactivate`. This
proposal adds no AuditEvent for queuing or sending _(assumed)_. If legal needs
proof that the guardian was told, the Job is not enough, because it is removed
30 days after it finishes. That would need a new audit action, and so another
change to `audit_event_action_check`.

## Alternatives

| Choice | Why not proposed |
|--------|------------------|
| Add the kind in the API's own `db/migrations` now | Faster, but the API schema moves further from `commons` |
| Wait until email is designed | Enrolments of minors in the meantime leave no record that a message is owed |
| Use a Notice | A guardian is not a User |

## Open questions

1. Is a reactivated Enrolment (after `withdrawn` or `removed`) a new message?
2. A learner turns 18 before the Job runs. Send or drop?
3. Does legal need a lasting record that the guardian was told?
4. `GET /jobs/{job}` shows a Job to its creator and to a `run.write` holder on
   the Run (checked in `internal/jobs/handlers.go`). Is that fine here?
5. Should enrolments of minors made before this change get a message?

## Approval

Decision:

By, date:
