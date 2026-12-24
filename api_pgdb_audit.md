# Audit: API moved onto pgdb Core migrations, tested and merged

Date: 2026-12-23
Repositories: `api`, `commons`, `pgdb` of `coe-dsai-tilp`

## Summary

The API (`final-api`) now runs on Core's migrations from pgdb `develop`, the one
source of truth for them since 2026-12-23. It failed against that schema at first:
the new `access_check()` takes different arguments. The API was changed to match.
Its Postman collection was also repaired, because two of its parts never reached the API
properly. Everything was merged into `final-api` as PR #3.

| Check, on a fresh database from pgdb `develop` `0cc0dee` | Before | After |
|---|---|---|
| `go test -count=1 ./...` | 55 passed, 19 failed | 74 passed, 0 failed, 0 skipped |
| Newman, full collection | 219 of 262 assertions passed | 323 of 323 passed (180 requests) |

The merged `final-api` (`03f4e32`) has the same code as the tested commit `6af41ef`.
pgdb `develop` was still at `0cc0dee` when this was checked.

## 1. Repositories pulled

| Repo | Branch | Result |
|---|---|---|
| `commons` | `develop` | 5 commits pulled (docs, audit logs) |
| `pgdb` | `master` | 20 commits pulled (`src/schema.sql`, migrations, migration tests) |
| `api` | `feature/a-runs-content-platform` → `final-api` | The old branch was deleted on GitHub. `final-api` contains all of its commits, so the checkout moved there. |

## 2. Testing `final-api` against pgdb `develop`

All tests used throwaway databases (UTF-8, `English_India.1252`) on a local
PostgreSQL 18.2, and a separate checkout of pgdb `develop`.

### 2.1 First pgdb `develop` (`87220b1`)

- **With the API's own `db/migrations`: failed.** Migration stopped at
  `20261223150000_app_user_display_name`, because `display_name` already exists.
  pgdb had taken over the API's five stop-gap migrations.
- **With pgdb's migrations plus the API's `access_check()` on its own:** 18 migrations applied,
  and `go test` passed: 74 of 74, unseeded and seeded.

### 2.2 pgdb `develop` moved to `0cc0dee`

`0cc0dee` added `20261223190000_access_check.sql` (from `rbac`), which changed the
permission check:

| | Old (API) | New (pgdb) |
|---|---|---|
| Signature | `access_check(user, permission, text[], uuid[])` | `access_check(user, permission, jsonb)` |
| Scope chain | two parallel arrays | `[{"type":"run","id":…},{"type":"course","id":…},{"type":"org","id":…}]` |
| User not active | grants count | holds nothing |
| Platform grant | counts if the chain names the platform | always counts |

With pgdb's migrations alone: **19 test failures** (15 tests and 4 subtests). All
23 server errors were `function access_check(unknown, unknown, text[], uuid[]) does not exist`.

## 3. Code changes (PR #3, merged into `final-api`)

Branch `feature/pgdb-core`, made from `final-api` at `30a4759`:

**`5828000` Use Core's migrations and access_check() from pgdb**
- `internal/authz/authz.go`: `Allowed()` sends the chain as `jsonb`. New helpers
  `RunChainSQL`, `CourseChainSQL` and `OrgChainSQL` build it for checks inside SQL.
- The SQL call sites were changed in `internal/catalogue/handlers.go`, `internal/runs/runs.go` and
  `internal/users/admin.go`. In `admin.go`, `orgMemberRead` is now a `var`, because it calls a function.
- `cmd/migrate/main.go`: the default folder is `../pgdb/src/core/migrations`. The
  `commons` folder, `db/migrations` and the nested `database/pgdb` lookup were removed (pgdb's
  handover asked for that last one).
- `db/migrations/` (five files) removed.
- `README.md`: new migrations folder, layout table, and a note on rebuilding old databases.

**`6af41ef` Fix the Member C and upload requests of the Postman collection** (see section 4)

After the change: `go build`, `go vet` and `gofmt` are clean. `go test` passes 74 of 74, unseeded and
seeded.

The commits have no `Co-Authored-By` trailer, following the repository rule "No trailers in
commit messages" (`docs/work-split/README.md`).

## 4. Postman collection (`postman/commons-api.postman_collection.json`)

### 4.1 Problems found

| Part | Problem | Effect |
|---|---|---|
| Member C (24 requests) | Paths repeated `api/v1` on top of `baseUrl` | Every request went to `/api/v1/api/v1/...`, so 404 "No such endpoint" |
| Member C | Hand-written `Authorization` headers, overridden by the collection's bearer auth | Every request ran as the learner journey's user |
| Member C | `token`, `adminToken`, `targetUser`, `org`, `grant`, ETags were never set | Even correct URLs could not work |
| Member C | "Request erasure" ran as whoever the token was | It would erase that user |
| 22 loose requests (uploads, revisions, question bank, progress) | `run`, `upload`, `enrolment`, `course`, `job`, `version`, `item` were never set | Literal `{{run}}` in URLs, so 404 |
| Loose requests | No `partFile`, no matching digests, and the upload was deleted before the revision used it | The upload chain could not pass |

### 4.2 Fixes

- **Member C (now 37 requests):** uses the request auth of the other folders
  (`dev:qa_padmin` for user admin and roles, `dev:qa_admin` for grants, Org and
  Courses). It makes a fresh `dev:pm_c_<time>` user for suspend, identity correction and
  erasure, saves its IDs and ETags, gives role names and course slugs a new value on each run, and
  puts the Org name back. It adds checks for refusals (404/403/409/412/428).
- **Folder 12 "Uploads, revisions, question bank, progress" (33 requests):** replaces the loose
  requests, in order:
  - The 16-byte test file, its SHA-256 and its `Content-Digest` are made in a pre-request script.
  - The question bank upload is sent and completed before the build.
  - A separate upload is used for the delete.
  - The progress steps use a fresh learner on the running Run `b71-001`.
  - With no worker, the reads of question bank versions and certificates expect 404.
- The collection description and the README "Newman" section were updated.
- One expectation of mine was corrected: a second DELETE of an upload returns 204, as
  `commons/docs/api.md` says.

### 4.3 Upload store

The API's uploads need an S3-compatible store. MinIO no longer publishes free
images (Docker Hub and quay.io both refused). SeaweedFS (`chrislusf/seaweedfs`) runs
instead, in Docker, on `127.0.0.1:8333`, with an `uploads` bucket and local-only
credentials. It checks request signatures, so it also tests the API's S3 signing.

### 4.4 Results

| Run | Assertions passed | Failed |
|---|---|---|
| Original collection, no store | 219 of 262 | 43 (24 Member C, 19 loose) |
| Member C fixed | 278 of 297 | 19 (loose) |
| Folder 12 added, no store | 301 of 323 | 22 (storage only) |
| **With SeaweedFS** | **323 of 323** | **0** |

The 8 failures in a Postman app run (315 of 323) came from running without first
running `qa-setup.sql`. That run was reproduced. With the reset, two runs in a row both passed 323 of 323.

## 5. Not merged

A change to `postman/qa-setup.sql` was made but not committed: `b71-001` holds two
learners, so folder 12's progress steps fail from the third run on a database. The change
removes the enrolments of `dev:pm_p_*` learners. `final-api` was left as merged, at
the owner's choice. Without the change, rebuild the database or free the places by hand.

## 6. Limits of the testing

- All runs were local: PostgreSQL 18.2, `DEV_AUTH=1` dev tokens (no OIDC), and SeaweedFS rather than AWS S3.
- The tests connected as the `postgres` superuser, not as `commons_app`.
- No job worker exists. Revision and question bank builds were only checked as queued. Question bank
  versions and certificates are never made.
- No test covers the two rules `access_check()` changed (users who are not active hold nothing;
  platform grants always count).
- `TestMemberCOrgCourseWrites` fails when run twice on the same database (its course
  search pages past its own fixture). It was not changed.

## 7. For anyone running the API locally

1. Put `pgdb` on `develop`, next to `api`. `master` has no `src/core/migrations` yet.
2. Rebuild any database built with the old `db/migrations`, for example `commons_dev`:
   `migrate up` stops at `display_name`.
3. Before each full Postman run, run `postman/qa-setup.sql`.
4. For folder 12, start the API with `S3_ENDPOINT`, `S3_REGION`, `S3_UPLOADS_BUCKET`,
   `S3_ACCESS_KEY` and `S3_SECRET_KEY`.

## 8. Open items

- `master` is a separate, older history (5 commits not on `final-api`, 57 the other
  way). `final-api`, and so this work, is not on `master` yet. GitHub's Contributors list only counts
  the default branch (`master`).
- pgdb's handover asks `commons` to update `docs/api.md`, `docs/data-model.md` and
  `src/API/api.json` (`last_auth_time`, Job kinds, settings, audit actions).
