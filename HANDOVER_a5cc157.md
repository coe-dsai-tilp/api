# Handover: api, `final-api` at a5cc157

Date: 2026-12-23.
Spec: `commons`, branch `develop`, commit efb7e51.
No release or deployment exists yet.

This file is in the commit after a5cc157. `final-api` is pushed with it.

## Where things stand

- The API was audited against `commons` twice. The current report is
  [docs/audit/audit-log-20261222-201315.md](docs/audit/audit-log-20261222-201315.md).
  Details of some older findings are in
  [docs/audit/audit-log-20261222-130454.md](docs/audit/audit-log-20261222-130454.md).
- `go build`, `go vet` and `gofmt` are clean. `go test ./...` passes on
  PostgreSQL 18.7, on a seeded and an unseeded database.
- No High finding is open.
- No finding is left that the API can fix without someone else's answer,
  apart from what is deferred or accepted.

| Severity | Resolved | Unresolved |
|----------|----------|------------|
| High | 9 | 0 |
| Medium | 35 | 5 |
| Low | 16 | 1 |
| Bad input 500s (one row) | 1 | 0 |
| **Total** | **61** | **6** |

All 6 unresolved carry over from the previous audit, which left 24 open.
18 of those are resolved since.

| Severity | Open at the previous audit | Resolved since | Carried over |
|----------|----------------------------|----------------|--------------|
| High | 1 | 1 | 0 |
| Medium | 16 | 11 | 5 |
| Low | 7 | 6 | 1 |
| **Total** | **24** | **18** | **6** |

## The 6 unresolved

| ID | What | State |
|----|------|-------|
| M16 | No `user.login` AuditEvent | Proposed to the migrations team: a `last_auth_time` column |
| M18 | A minor's guardian is not told | Proposed: a `guardian.notify` Job kind. The email path is not designed |
| M22 | No depth caps, `truncated`, `limit=all` or `query.unbounded` | Proposed: every limit as a platform setting. No API work until the team decides |
| M25 | `certificate_rules` accepts any object | Deferred. Certificates are future work |
| M26 | No `notice.fanout` Job | Open. Users are told today, in the same call. A queued Job would tell no one until a worker exists |
| L6 | A crash leaves an `Idempotency-Key` stuck for 24 hours | Accepted. The failure is safe: nothing runs twice |

The proposals are in [docs/proposals](docs/proposals). None is approved or
implemented, and their SQL has not been run.

- [M16](docs/proposals/m16-last-auth-time.md): the `ETag` of a User comes from
  `updated_at`. A new sign-in on one device would make a pending profile save
  on another fail once with `412`, unless the trigger leaves the column out.
- [M18](docs/proposals/m18-guardian-notify.md): the kind list must keep
  `notice.fanout`, which only this repo's migration adds. Finished Jobs are
  removed after 30 days, so a Job is no lasting proof that a guardian was told.
- [M22](docs/proposals/m22-search-limits.md): api.md records as decided that
  `page_size_max` can only lower a ceiling of 100 fixed in code. The proposal
  asks the team whether that stays.

## Commits since the last handover

The handover before this one was for ac9fc56. All commits below are by
B.V. Raghav.

| Commit | What |
|--------|------|
| `3eaabb0` | Handover and audit update |
| `a297b21` | M8: `user.read` at an Org reaches its members |
| `bf654ad` | M36: an erased User is no longer returned to others |
| `f891b03` | M17: the forum's Notice call writes `notice.create` |
| `74a7662` | M31: builds have listed audit objects. M37: `POST /orgs` works |
| `f4d881c` | M15: queue `repo.sync_access` |
| `97f56dc` | M9: the forum can look up display names |
| `9dd0c9c` | M19: queue `certificate.issue`. U1: keep the erasure grace period |
| `835d051`, `2fa2e22` | M16 proposal |
| `c7315ef` | M18 proposal |
| `6b08b5f` | M22 proposal |
| `d4e8b95` | M23: rate limit on `POST /users/search` |
| `0ce8a5d` | M25 deferred |
| `d27bf97` | L17: `public_base` whenever the public copy holds something. L6 accepted |
| `a5cc157` | README and audit update |

This push also carries `f3459e6` (low fixes, build outputs untracked),
`211900d` (handover) and `ac9fc56` (H6).

## What changes for a client or an operator

- Run `go run ./cmd/migrate up`. The new
  `20261223000000_api_audit_org_create` is needed for `POST /orgs`.
- New setting `USER_SEARCH_RATE_LIMIT`, default 30 a minute per User.
- The forum may call `POST /users/lookup` with its service token. It gets
  `display_name` only.
- An `org_admin` can read the full record of Org members, everyone enrolled in
  the Org's Runs included. Each read is audited.
- `GET /users/{id}` answers `410` or `404` for an erased User.
- `public_base` now appears on Runs with teaser items, and no longer on Runs
  whose public copy would be empty.
- In audit search, `revision.build` has the Run as object and `qb.build` the
  Course. The Job id is in `detail.job`.
- A schedule revision keeps the public copy.

## What a worker still owes

No worker exists. These Jobs stay `queued`.

- `repo.sync_access`: the forge changes, the nightly reconcile (which also
  covers grants that start or end later), the sync after a first forge sign-in,
  and a sync when its own status move closes a Run.
- `user.erasure`: honour `params.not_before`, also when a Job is sent again.
  Jobs queued before `9dd0c9c` have none, so they carry no grace period.
- `certificate.issue`: judge the rules, make the serial and certificate, set
  `certified`, write the AuditEvent. Future work, with certificates.
- Public copies: write to `public/` and the revision's `s3_prefix`. Do not
  clean up a prefix that a later revision still uses. `public_base` says what
  the copy should hold, though none is built yet.

## Choices to confirm

The spec does not settle these.

From earlier rounds:

- Suspend without permission answers 404 (approved).
- Ending an ended grant gives 409.
- Course search sorted by `starts_at` uses the earliest matching Run.
- `platform_admin` cannot lose `role.update` (422).
- An upload part gets 10 minutes.
- The schedule shows only the items the outline shows the caller.

Decided by the user:

- A schedule revision keeps the public copy.
- Membership for `user.read` counts active grants at the Org, its Courses and
  its Runs.
- `notice.create`, `revision.build`, `qb.build` and `org.create` stay as audit
  actions. The `job` object type is not used.
- The user search limit is per signed-in User.

Assumed:

- An Org grant with `user.read` stands for `org_admin` on an erased User.
- The `params` of `repo.sync_access`, `certificate.issue` and `user.erasure`.
- Any non-null `certificate_rules` counts, `{}` too. A Run with none gives no
  certificate. No second Job unless the first failed. Rules set after a
  learner completes queue nothing for that learner.
- The user search limit is 30 a minute, counted in each process.

## For `commons`

The audit lists these under Fix in commons:

- Say which grants make a User a member of an Org.
- Add the four audit actions, and `POST /orgs`, to api.md. Move the database
  checks in `db/migrations` to commons.
- Give the Job `params`, and say what a suspended Run does to repository
  access.
- The public path is `public/` and the revision's `s3_prefix`.

## Noticed, not counted as findings

Found by reading, not run.

- A Course-scoped auditor cannot find `qb.build`, or the `upload.create` of a
  question bank, in audit search.
- The "my notices" and "my consents" lists ignore `page_size_max`.
- The `learner` grant path does not log the unsent guardian message.
- A change of a role's permissions queues no repository sync. api.md does not
  list it as a trigger.

## Yours to do

- **Send the three proposals** to the migrations team.
- **Tell the author of `a6a22f9`.** It was committed with conflict markers.
  Their local branch probably still has a different version of that work. If
  they merge or force push it, the conflicts or the older behaviour can come
  back. They should pull `final-api` first.
- **Add CI** that runs build, vet and tests with a database. There is none, so
  nothing stops a broken push.
- **Decide M26**, or leave it until a worker exists.

## `node_modules/`

- `f284328` committed it, 5743 files. `master` and `develop` do not have it.
- `f3459e6` untracks it, with `api.exe` and `server.log`. `package.json` and
  `package-lock.json` stay. This push takes it off `origin/final-api`. It stays
  in git history.
- A pull deletes these files from a checkout. Run `npm install` to get Newman
  back.

## Run the tests

The integration tests skip without `TEST_DATABASE_URL`, and `go test` still
reports success. Use a new database:

```sh
export DATABASE_URL='postgres://postgres@localhost:5432/commons_test?sslmode=disable'
go run ./cmd/migrate create
go run ./cmd/migrate up
TEST_DATABASE_URL="$DATABASE_URL" go test -count=1 ./...
```

## Before you run it

- `migrate seed` and `migrate drop` need `APP_ENV=development`.
- `DEV_AUTH=1` works only with `APP_ENV=development`, the default.
- `APP_ENV=production` needs `CURSOR_SECRET` and `CONTENT_TOKEN_SECRET`.
- A browser on another origin needs `CORS_ORIGINS`.
- Behind a proxy, set `CLIENT_IP_HEADER`, or all users share one course search
  limit.
- A database that applied the old `20261221000400` (before `bf53c13`) must be
  dropped and created again.

## Not checked

- A real OIDC broker, a real S3 store, any worker, a CDN, load, pgdb, Postman,
  `scripts/demo.sh` and the PowerShell scripts.
- The `commons` migration tests, against the SQL in the proposals.
- Suspend, unsuspend and identity correction against the erased-User rule.
- What the forum lookup returns for an erased User's `display_name`.

## Local only

`docs/audit/corrections-20261222-132658.patch` is untracked on purpose.
