# Forum Service

Standalone forum service for the Commons platform (`/forum/api/v1`). It has its
own PostgreSQL database (defined in `pgdb/src/forum`), authentication boundary,
migration runner, background worker, and HTTP process. It never reads or writes
Core's database.

## Layout

```text
cmd/forum/                 HTTP API service entry point
cmd/forum-migrate/         Forum-only migration runner (refuses Core/search dirs)
cmd/forum-worker/          Outbox Notice, attachment-purge, and cleanup worker
internal/forum/            Handlers, Core client, PGStore, idempotency, attachments, infractions, tests
internal/forummigrate/     dbmate-compatible forum migration runner & live RLS tests
internal/forumworker/      Sends the outbox of pgdb's forum database, and cleans up
```

The SQL migrations live solely in `pgdb` under `src/forum/migrations/`.

## Architecture & Core boundary

- **Core user endpoints (`/api/v1/*`):** called with the **caller's bearer token**
  - `GET /api/v1/users/me` — resolve Core user ID, display name, status, and whether on-boarding is finished
  - `GET /api/v1/users/me/permissions?names=...` — fresh per-request grants for the 10 forum permissions (`post.read`, `post.create`, `post.moderate`, `report.handle`, `run.write`, `content.read`, `grievance.handle`, `infraction.record`, `note.create`, `note.read`)
  - `GET /api/v1/runs/{run}` — asked when a caller names a Run that none of their grants covers. A Run that Core does not show them is `404`, like one that does not exist. A suspended User is not checked, as Core hides their grants, so their grievance can name such a Run
  - `POST /api/v1/users/lookup` — service-token lookup of display names only (batched ≤100 IDs)
- **Core internal endpoints (root path, no `/api/v1` prefix):** called with `FORUM_SERVICE_TOKEN`
  - `GET /internal/runs/{run}/scope` — Run/Course/Org hierarchy
  - `POST /internal/notices` — forum Notice creation (requires UUID `Idempotency-Key`, returns `201`)
  - `GET /internal/permission-holders` — who holds a permission at a place, for the worker and non-blocking `staff_note` audience warnings
- **Fail closed:** redirects are refused, responses are size-limited and strictly typed, and any Core outage/timeout/malformed response returns `503 service-unavailable`.
- **Suspended users:** when Core returns `suspended: true` (or `status: "suspended"/"erasure_pending"`), permission grants are stripped and callers retain grievance-only access (`GET /me/capabilities`, `GET /threads?type=grievance&mine=true`, reading/creating/replying to/withdrawing/attaching files to their own grievances only, and viewing their own infractions to appeal). All other list/search/read/write calls return `403 user-suspended`.
- **Before on-boarding is finished:** every call is `403 onboarding-required`, as in Core, but for `thread-types` and `GET /me/capabilities`, which then gives empty lists and `onboarding_required: true`. Suspended users are not asked for it.
- **Erased users:** `410 user-erased` on API calls; `POST /forum/api/v1/internal/erasures` calls `forum_erase_user(id)` with no caller set, anonymising `forum_user` to `"Deleted user"` while keeping posts/records per retention rules.

## HTTP API (`/forum/api/v1`)

| Method & Path | Auth | Behavior |
|---|---|---|
| `GET /healthz`, `GET /readyz` | Public | Liveness / readiness (`503` if DB or deps unavailable) |
| `GET /forum/api/v1/thread-types` | Public | Reference thread types incl. `ref_prefix` and `edit_minutes` (`Cache-Control: public, max-age=300`) |
| `GET /forum/api/v1/me/capabilities` | Bearer | Optional `?run=`. Returns `create`, `handle`, `infraction_record`, `suspended`, and `onboarding_required` when that is so |
| `POST /forum/api/v1/threads` | Bearer | Supports `Idempotency-Key` (UUID). `post_report` requires `reason`; `staff_note` requires `audience` (1–50 UUIDs, emits non-blocking `warnings` for run-scoped users lacking staff permissions); `grievance` accepts optional `infraction_id` to appeal. Sets `Location` and `ETag` |
| `GET /forum/api/v1/threads` | Bearer | Signed cursor pagination (`limit`, `cursor`) + filters (`type`, `run` UUID or short code, `course`, `org`, `status` single or CSV, `author`, `assignee`/`unassigned`, `q`, `mine`, `assigned_to_me`, `overdue`, `created_from`/`to`, `due_from`/`to`, `last_activity_from`/`to`) + `sort` (`-last_activity_at`, `due_at`, `-created_at`). Includes `reply_count` and `can` |
| `POST /forum/api/v1/threads/search` | Bearer | Same as `GET /threads`, supporting JSON body `status: {"in":[...]}` and `created_at`/`due_at`/`last_activity_at` `{from, to}` ranges |
| `GET /forum/api/v1/threads/{thread}` | Bearer | Accepts UUID or ref (`DIS-2026-000001`). Includes `reported_post` snapshot for `post_report` handlers only. Sets `ETag` |
| `PATCH /forum/api/v1/threads/{thread}` | Bearer | Requires `If-Match` (`428`/`412`). Author-only on open `discussion` or `staff_note` (5-minute edit window) |
| `POST /forum/api/v1/threads/{thread}/status` | Bearer | Requires `If-Match`. `resolution` required for `resolved`/`dismissed` (cleared on reopen); `removed` is terminal; self-withdrawal allowed on own open reports/grievances (grievances only when suspended) |
| `POST /forum/api/v1/threads/{thread}/assign` | Bearer | Requires `If-Match`. Handler-only; refused on `discussion`/`staff_note`, `excluded_id`, and author of `post_report`/`grievance` |
| `PUT /forum/api/v1/threads/{thread}/participants` | Bearer | Requires `If-Match`. Handler-only; refused on `discussion`/`staff_note` and `excluded_id`. UUIDs deduplicated, max 10 |
| `GET /forum/api/v1/threads/{thread}/events` | Bearer | Handler-only, signed cursor pagination (includes `reply_id` for `reply_status` events and `names` map for UUIDs in `detail`) |
| `GET /forum/api/v1/threads/{thread}/replies` | Bearer | Signed cursor pagination; internal replies hidden from non-handlers; removed reply `body` blanked for non-handlers; includes per-reply `etag` and `can` |
| `POST /forum/api/v1/threads/{thread}/replies` | Bearer | Supports `Idempotency-Key`. Internal replies disallowed on `staff_note`. `409 thread-closed` when the thread is not open or in progress. Sets `Location` and `ETag` |
| `PATCH /forum/api/v1/replies/{id}` | Bearer | Requires `If-Match`. Author-only (respects `edit_minutes`) |
| `POST /forum/api/v1/replies/{id}/status` | Bearer | Requires `If-Match`. Handler-only (disallowed on `staff_note`); `removed` is terminal |
| `GET /forum/api/v1/threads/{thread}/attachments` | Bearer | Metadata only (no download URLs for pending/blocked files) |
| `POST /forum/api/v1/threads/{thread}/attachments` | Bearer | Supports `Idempotency-Key`. Open threads and visible replies only; validates filename/MIME/size/SHA-256; returns short-lived signed `PUT` URL |
| `GET /forum/api/v1/attachments/{id}` | Bearer | Includes signed `GET` URL only when `scan_status == "clean"` |
| `GET /forum/api/v1/attachments/{id}/download` | Bearer | `409` pending, `403` blocked, `200` with signed URL when clean |
| `POST /forum/api/v1/infractions` | Bearer | Supports `Idempotency-Key`. Requires `infraction.record`; refused when caller authored the linked `post_report` |
| `GET /forum/api/v1/infractions` | Bearer | Signed cursor pagination + filters (`user`, `run`, `status`) |
| `GET /forum/api/v1/infractions/{id}` | Bearer | Accepts UUID or `INF-...` ref. Sets `ETag` |
| `POST /forum/api/v1/infractions/{id}/overturn` | Bearer | Requires `If-Match`. Appeal handler only (never the recorder) |
| `POST /forum/api/v1/internal/erasures` | Callback token | Constant-time auth; calls `forum_erase_user($1::uuid)` with `forum.user_id` unset |
| `POST /forum/api/v1/internal/notes` | Callback token | Requires UUID `Idempotency-Key`; creates a `staff_note` for rejected Runs (best-effort call from Core `POST /runs/{run}/reject` when `FORUM_URL` & `FORUM_CALLBACK_TOKEN` are set) |

- `author`, `assignee`, `actor`, `run`, `subject`, `target`, `thread` and `reply` have the shape of commons `docs/forum/api.md`, beside the flat fields (`author_id`, `run_id`, ...) that came first. A user object is left out when the name is not known. `run` holds only the `id`, because the forum does not store the short code or the name.
- All timestamps are serialized in IST (`+05:30`) via `internal/ist`.
- PostgreSQL errors from `pgdb/src/forum` (`23514`, `23505`, `23503`, `22P02`, `42501`, `pgx.ErrNoRows`) are mapped to `4xx` RFC 9457 problems without exposing SQL or private-thread existence.
- `idempotency_key` (PK `(user_id, key uuid)`) is **enabled by default** (`FORUM_DB_IDEMPOTENCY=0` opts out to in-memory). Same key/request replays stored responses (incl. 4xx); 5xx releases the key, unless the DB transaction has committed or may have, because the connection was lost during the commit. A retry then gets `409 idempotency-in-progress` and nothing is saved twice; client disconnect does not cancel an in-flight keyed request.

## Database roles & migrations

| Role | Used by | Privileges |
|---|---|---|
| Migration owner | `cmd/forum-migrate` | Owns tables and functions; never used at runtime |
| `forum_app` | `cmd/forum` | Subject to RLS (`forum.user_id` & `forum.grants` set per transaction); `DELETE` on own `idempotency_key` rows only; cannot read `outbox`, write `thread_event`, or update `attachment.scan_status` |
| `forum_worker` | `cmd/forum-worker` & optional `FORUM_ERASURE_DATABASE_URL` | Sees all rows; claims/updates `outbox` via `forum_outbox_take`/`forum_outbox_done`; updates `attachment.scan_status`; executes `forum_cleanup()` and `forum_erase_user(uuid)` |

## Worker

`cmd/forum-worker` works on the forum database of `pgdb`. The contract is "For the worker" in
its `docs/forum/data-model.md`. More than one worker at a time is fine.

- **Notices:** `forum_outbox_take()` gives messages that are due, one for each person. The worker
  sends `ref` to Core's `POST /internal/notices`, with the `id` of the message as the
  `Idempotency-Key`, so a repeat makes no second Notice.
- **Files:** `attachment.purge` deletes `storage_key` from the attachment store.
- **Retries:** the database decides. A message that failed comes back after 1, 2, 4, ... minutes,
  at most 6 hours. After the tenth try it gets `failed_at` and stays for someone to look at, with
  `last_error`. One that never comes to an end, because it crashes the worker, gets it too. A 404
  from Core is tried again, because a wrong `CORE_URL` gives one as well.
- **Everyone who holds a permission**, such as for a new grievance or report: the worker asks Core's
  `GET /internal/permission-holders` who they are, and adds one message for each.
- **Clean-up:** `forum_cleanup()` at the start and then hourly (`FORUM_WORKER_CLEANUP_INTERVAL`).

## Run & test

```powershell
cd g:\Immersive_learning_project\api

# 1. Create and migrate the forum database using pgdb's migrations (refuses Core/search dirs)
$env:FORUM_DATABASE_URL="postgres://owner:pass@localhost:5432/forum?sslmode=disable"
$env:FORUM_MIGRATIONS_DIR="../pgdb/src/forum/migrations"
go run ./cmd/forum-migrate create
go run ./cmd/forum-migrate up
go run ./cmd/forum-migrate status

# 2. Run the HTTP API
$env:DATABASE_URL="postgres://forum_app_login:pass@localhost:5432/forum?sslmode=disable"
$env:FORUM_ERASURE_DATABASE_URL="postgres://forum_worker_login:pass@localhost:5432/forum?sslmode=disable"
$env:CORE_URL="http://localhost:8080"
$env:FORUM_SERVICE_TOKEN="dev-forum-service-token"
$env:FORUM_CALLBACK_TOKEN="dev-forum-callback-token"
$env:FORUM_DB_IDEMPOTENCY="1"
$env:APP_ENV="development"   # the default. Any other value refuses DEV_AUTH=1
$env:DEV_AUTH="1"
go run ./cmd/forum

# 3. Run the background worker (same database!)
$env:FORUM_WORKER_DATABASE_URL="postgres://forum_worker_login:pass@localhost:5432/forum?sslmode=disable"
go run ./cmd/forum-worker

# 4. Unit tests (no DB required)
go test -v ./internal/forum/... ./internal/forummigrate/... ./internal/forumworker/...

# 5. Live PostgreSQL tests against pgdb/src/forum/migrations (each time with new, empty databases)
$env:FORUM_MIGRATIONS_DIR="../pgdb/src/forum/migrations"
$env:FORUM_TEST_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_rls_test?sslmode=disable"
$env:FORUM_E2E_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_e2e_test?sslmode=disable"
$env:FORUM_WORKER_TEST_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_worker_test?sslmode=disable"
go test -v -count=1 ./internal/forummigrate/... ./internal/forum/... ./internal/forumworker/...
```
