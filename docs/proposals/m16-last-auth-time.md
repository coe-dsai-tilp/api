# Proposal: `app_user.last_auth_time`

For: the migrations team (`commons/src/migrations`).
From: the Core API, audit finding M16.
Date: 2026-12-23. Spec read: `commons` at efb7e51.

Status: **proposed, not approved, nothing implemented.**

## Problem

api.md section 3 says `user.login` is written for "the first call after a new
sign-in, seen from the token's `auth_time` claim when the provider sends it.
Otherwise login events come from the provider's own logs".

The API writes no `user.login` today. To know that a sign-in is new, it has to
remember the last one it saw. No column holds that.

## Proposed column

| Table | Column | Type | Null |
|-------|--------|------|------|
| `app_user` | `last_auth_time` | `timestamptz` | yes |

Null means no token with `auth_time` has been seen. No default, no backfill and
no index. It is only read and written by primary key.

## Suggested migration

Two files, one concern each. These are suggestions. The team names and owns
them.

`YYYYMMDDHHMMSS_app_user_last_auth_time.sql`

```sql
-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user ADD COLUMN last_auth_time timestamptz;

-- migrate:down
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user DROP COLUMN last_auth_time;
```

A later file, after the code that erases the column is deployed:

```sql
-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user ADD CONSTRAINT app_user_erased_no_auth_time
  CHECK (status <> 'erased' OR last_auth_time IS NULL) NOT VALID;

-- migrate:down
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user DROP CONSTRAINT app_user_erased_no_auth_time;
```

And a third, as conduct-migrations.md asks:

```sql
-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user VALIDATE CONSTRAINT app_user_erased_no_auth_time;

-- migrate:down
SET LOCAL lock_timeout = '5s';
```

The first file is an expand step. The running version ignores the column.
Commit `src/schema.sql` with it and run `src/migrations/tests/run.sh`. Neither
has been done for this proposal, and the SQL has not been run.

## Suggested data-model.md wording

A row in the User table:

> | `last_auth_time` | timestamptz, null | The newest `auth_time` seen in a
> token. Used to write `user.login` once per sign-in. Cleared by erasure |

## How the API would use it

On a signed-in request whose token has `auth_time`:

1. Compare it with the value already loaded with the User. If it is not newer,
   stop. No extra query on most requests.
2. Otherwise, in one transaction:

   ```sql
   UPDATE app_user SET last_auth_time = $2
    WHERE id = $1 AND (last_auth_time IS NULL OR last_auth_time < $2);
   ```

3. Only if one row changed, write `user.login`. Parallel first calls then
   write one event.

Also:

- A token with no `auth_time` does nothing.
- Dev tokens (`DEV_AUTH=1`) are left out _(assumed)_. Their `auth_time` is
  the time of each request, so every call would look like a new sign-in.
  Tests need a token with a fixed `auth_time`.
- The first call of a new User writes `user.create` and `user.login`
  _(assumed)_.

## Erasure

The time a person last signed in is data about that person _(assumed; legal
to confirm)_. The `user.erasure` Job should set it to null, with the other
personal fields.

The `app_user_erased_scrubbed` constraint lists the fields that must be null on
an erased row. It does not name this column, so it does not enforce it. The
second migration above adds a separate constraint, so the old one is left
alone.

The `user.login` AuditEvents stay, as other AuditEvents do.

## Alternative considered

Look up an earlier `user.login` with the same `auth_time` in `audit_event`,
with a small cache in the API. It needs no schema change. It needs a per-user
lock, and a query on a partitioned table that grows.

The column was chosen for this proposal on 2026-12-23. It is one value on a row
the API already reads, and the update itself prevents duplicates.

## Effects to know

- Any update of `app_user` moves `updated_at` _(assumed from the trigger)_. The
  API builds the User's `ETag` from `updated_at` (checked in
  `internal/web/etag.go`). So a new sign-in on one device makes another
  device's `If-Match` fail with `412` once.
- Only a newer `auth_time` is logged. If a user signs in on device A, then on
  device B, and B calls first, the sign-in on A is not logged.

## Open questions

1. Is losing the event in the two device case acceptable? Comparing with "not
   equal" instead would log again each time the two devices take turns.
2. Should the column stay out of `updated_at`, by changing the trigger?
3. Does erasure need the constraint, or is the Job enough?
4. Should `GET /users/me` or an admin view show the value? This proposal says
   no.

## Approval

Decision:

By, date:
