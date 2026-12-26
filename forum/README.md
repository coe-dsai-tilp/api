# Forum Service

Standalone forum service for the Commons platform (`/forum/api/v1`). It has its
own PostgreSQL database, authentication boundary, migration runner, background
worker, and HTTP process. It never reads or writes Core's database.

> **Status note:** Person B's HTTP API, auth, and Core integration are complete.
> Person A's deliverables (migrations hardening, `cmd/forum-migrate`, and
> `cmd/forum-worker`) are included **tentatively for testing and review** by
> `@Abhi2939` before production sign-off.

## Layout

```text
cmd/forum/                 HTTP API service entry point
cmd/forum-migrate/         Forum-only migration runner (refuses Core/search dirs)
cmd/forum-worker/          Outbox Notice, attachment-purge, and cleanup worker
internal/forum/            Handlers, Core client, PGStore, idempotency, attachments, tests
internal/forummigrate/     dbmate-compatible forum migration runner & live RLS tests
internal/forumworker/      Outbox claiming, retry/backoff, recipient & purge logic
forum/migrations/          Forum database SQL migrations (6 drafts + hardening)
```

## Architecture & Core boundary

- **Core user endpoints (`/api/v1/*`):** called with the **caller's bearer token**
  - `GET /api/v1/users/me` — resolve Core user ID, display name, and status
  - `GET /api/v1/users/me/permissions?names=...` — fresh per-request grants (no cross-request cache)
  - `POST /api/v1/users/lookup` — service-token lookup of display names only (batched ≤100 IDs)
- **Core internal endpoints (root path, no `/api/v1` prefix):** called with `FORUM_SERVICE_TOKEN`
  - `GET /internal/runs/{run}/scope` — Run/Course/Org hierarchy
  - `POST /internal/notices` — forum Notice creation (requires UUID `Idempotency-Key`, returns `201`)
- **Fail closed:** redirects are refused, responses are size-limited and strictly typed, and any Core outage/timeout/malformed response returns `503 service-unavailable`.
- **Suspended users:** when Core returns `suspended: true` (or `status: "suspended"/"erasure_pending"`), permission grants are stripped and callers retain grievance-only access (`GET /me/capabilities`, creating/replying to grievances).
- **Erased users:** `410 user-erased` on API calls; `POST /forum/api/v1/internal/erasures` anonymises the user in `forum_user` to `"Deleted user"` while keeping posts/records per retention rules.

## HTTP API (`/forum/api/v1`)

| Method & Path | Auth | Behavior |
|---|---|---|
| `GET /healthz`, `GET /readyz` | Public | Liveness / readiness (`503` if DB or deps unavailable) |
| `GET /forum/api/v1/thread-types` | Public | Reference thread types (`Cache-Control: public, max-age=300`) |
| `GET /forum/api/v1/me/capabilities` | Bearer | Optional `?run=`. Suspended users get `create: ["grievance"]` |
| `POST /forum/api/v1/threads` | Bearer | Supports `Idempotency-Key` (UUID). Sets `Location` and `ETag` |
| `GET /forum/api/v1/threads` | Bearer | Signed cursor pagination (`limit`, `cursor`) + filters (`type`, `run`, `status`, `q`) |
| `POST /forum/api/v1/threads/search` | Bearer | Same as `GET /threads`, parameters in JSON body |
| `GET /forum/api/v1/threads/{thread}` | Bearer | Accepts UUID or ref (`DIS-2026-000001`). Sets `ETag` |
| `PATCH /forum/api/v1/threads/{thread}` | Bearer | Requires `If-Match` (`428`/`412`). Author-only on open discussions |
| `POST /forum/api/v1/threads/{thread}/status` | Bearer | Requires `If-Match`. `resolution` required for `resolved`/`dismissed`; `removed` is terminal |
| `POST /forum/api/v1/threads/{thread}/assign` | Bearer | Requires `If-Match`. Handler-only |
| `PUT /forum/api/v1/threads/{thread}/participants` | Bearer | Requires `If-Match`. Handler-only, UUIDs deduplicated, max 10 |
| `GET /forum/api/v1/threads/{thread}/events` | Bearer | Handler-only, signed cursor pagination |
| `GET /forum/api/v1/threads/{thread}/replies` | Bearer | Signed cursor pagination; internal replies hidden from non-handlers |
| `POST /forum/api/v1/threads/{thread}/replies` | Bearer | Supports `Idempotency-Key`. Sets `Location` and `ETag` |
| `PATCH /forum/api/v1/replies/{id}` | Bearer | Requires `If-Match`. Author-only |
| `POST /forum/api/v1/replies/{id}/status` | Bearer | Requires `If-Match`. Handler-only; `removed` is terminal |
| `GET /forum/api/v1/threads/{thread}/attachments` | Bearer | Metadata only (no download URLs for pending/blocked files) |
| `POST /forum/api/v1/threads/{thread}/attachments` | Bearer | Supports `Idempotency-Key`. Validates filename/MIME/size/SHA-256; returns short-lived signed `PUT` URL |
| `GET /forum/api/v1/attachments/{id}` | Bearer | Includes signed `GET` URL only when `scan_status == "clean"` |
| `GET /forum/api/v1/attachments/{id}/download` | Bearer | `409` pending, `403` blocked, `200` with signed URL when clean |
| `POST /forum/api/v1/internal/erasures` | Callback token | Constant-time auth; calls `forum_anonymise_user($1::uuid)` |

- All timestamps are serialized in IST (`+05:30`) via `internal/ist`.
- PostgreSQL errors (`23514`, `23505`, `23503`, `22P02`, `42501`, `pgx.ErrNoRows`) are mapped to `4xx` RFC 9457 problems without exposing SQL or private-thread existence.
- `POST /forum/api/v1/internal/notes` is **deferred** until Core's rejection-job contract and idempotency are confirmed (see `forums-api-plan.md`).

## Database roles & migrations

| Role | Used by | Privileges |
|---|---|---|
| Migration owner | `cmd/forum-migrate` | Owns tables and functions; never used at runtime |
| `forum_app` | `cmd/forum` | Subject to RLS (`forum.user_id` & `forum.grants` set per transaction); cannot read `outbox`, write `thread_event`, delete rows, update `attachment.scan_status`, or execute `forum_anonymise_user` / `forum_cleanup_expired` |
| `forum_worker` | `cmd/forum-worker` & `FORUM_ERASURE_DATABASE_URL` | Sees all rows; claims/updates `outbox`; updates `attachment.scan_status`; executes `forum_anonymise_user` and `forum_cleanup_expired` |

Migrations in `forum/migrations/` (applied in version order with SHA-256 checksum drift detection and advisory lock `commons-forum-migrations`):

1. `20261216000000_baseline.sql` — IST timezone, roles, `forum_uid()`, `forum_has()`, `forum_is_worker()`
2. `20261216000100_types.sql` — `thread_type` reference data
3. `20261216000200_forum_user.sql` — display-name cache (no legal names)
4. `20261216000300_thread.sql` — `thread`, `reply`, `attachment`, `thread_event`, `outbox`, triggers
5. `20261216000400_rls.sql` — RLS policies and handler/visibility functions
6. `20261216000500_cleanup.sql` — `forum_cleanup_expired()`, `forum_anonymise_user(uuid)`
7. `20261227000100_hardening.sql` — fixes and additions:
   - `thread_before_insert()` checks `NOT FOUND` for missing/invisible `post_report` targets (`23514` instead of `55000`).
   - `reply_before_update()` restricts `reply.status` changes to handlers.
   - `forum_cleanup_expired()` skips expired threads still referenced by surviving `post_report`s (avoids FK `23503` aborts) and deletes expiring `post_report`s before their target threads/replies.
   - Adds outbox retry/claim columns (`attempts`, `next_attempt_at`, `locked_at`, `last_error`, `idempotency_key` + `outbox_claim_idx`).
   - Adds durable `forum_idempotency_key` table with RLS policies (enable via `FORUM_DB_IDEMPOTENCY=1`).

## Worker & outbox contract

- **Outbox event kinds:**
  - `thread.created`: `{"ref", "type"}` → notifies assignee if set.
  - `thread.status`: `{"ref", "from", "to"}` → notifies author, participants, assignee.
  - `thread.assigned`: `{"ref", "to"}` → notifies new assignee.
  - `thread.reply`: `{"reply_id", "by"}` → notifies author, participants, assignee (excluding `by`). Internal replies never insert outbox rows.
  - `attachment.purge`: `{"storage_key"}` → deletes object from the attachment store.
- **Claim & retry:** claims use `FOR UPDATE SKIP LOCKED` with a 2-minute lease. Core Notice calls use a deterministic UUID `Idempotency-Key` derived per `(outbox.idempotency_key, recipient_id)`. Failures increment `attempts` with bounded exponential backoff (`5s` base, `15m` max, `8` max attempts); exhausted rows stay `sent_at IS NULL` with `last_error` logged.
- **Cleanup:** `forum_cleanup_expired()` runs hourly (`FORUM_WORKER_CLEANUP_INTERVAL`), queuing `attachment.purge` before deleting expired closed threads and removing sent outbox rows older than 30 days.

## Environment variables

| Variable | Service | Default | Purpose |
|---|---|---|---|
| `DATABASE_URL` | All | required | PostgreSQL DSN (runtime sets `ROLE forum_app` / `forum_worker`) |
| `FORUM_DATABASE_URL` | migrate | `DATABASE_URL` | Migration owner DSN |
| `FORUM_ERASURE_DATABASE_URL` | api | `DATABASE_URL` | `forum_worker` DSN for `POST /internal/erasures` |
| `FORUM_WORKER_DATABASE_URL` | worker | `DATABASE_URL` | `forum_worker` DSN |
| `CORE_URL` | api, worker | required | Core base URL |
| `FORUM_SERVICE_TOKEN` | api, worker | required | Outbound bearer token for Core service calls |
| `FORUM_CALLBACK_TOKEN` | api | `FORUM_SERVICE_TOKEN` | Inbound bearer token for Core → forum callbacks |
| `OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_JWKS_URL` | api | unless `DEV_AUTH=1` | OIDC RS256 verification |
| `DEV_AUTH` | api | `0` | `1` only outside `APP_ENV=production` |
| `APP_ENV` | api, migrate | — | `production` enforces secrets & disables `DEV_AUTH` / `drop` |
| `FORUM_ADDR` | api | `:8090` | HTTP listen address |
| `CORE_TIMEOUT` | api, worker | `3s` / `5s` | Per-request timeout for Core calls |
| `CURSOR_SECRET` | api | local default | ≥32 chars HMAC secret in production |
| `FORUM_DB_IDEMPOTENCY` | api | `0` | Set to `1` to use `forum_idempotency_key` table |
| `PROBLEM_BASE` | api | `https://commons.example/problems/` | RFC 9457 `type` prefix |
| `CORS_ORIGINS` | api | empty | Comma-separated allowed browser origins |
| `FORUM_S3_ENDPOINT`, `FORUM_S3_BUCKET`, `FORUM_S3_ACCESS_KEY`, `FORUM_S3_SECRET_KEY` | api, worker | optional | Dedicated S3/MinIO bucket for attachments & purge |
| `FORUM_S3_REGION` | api, worker | `us-east-1` | SigV4 region |
| `FORUM_ATTACHMENT_MAX_BYTES` | api | `10485760` (10 MiB) | Max attachment size |
| `FORUM_WORKER_POLL_INTERVAL` | worker | `5s` | Outbox poll interval |
| `FORUM_WORKER_CLEANUP_INTERVAL` | worker | `1h` | `forum_cleanup_expired()` interval |
| `FORUM_WORKER_BATCH_SIZE` | worker | `20` | Max outbox rows claimed per pass |
| `FORUM_WORKER_MAX_ATTEMPTS` | worker | `8` | Retry cap before dead-lettering |

## Run & test

```powershell
cd g:\Immersive_learning_project\api

# 1. Create and migrate the forum database (refuses Core/search dirs)
$env:FORUM_DATABASE_URL="postgres://owner:pass@localhost:5432/forum?sslmode=disable"
go run ./cmd/forum-migrate create
go run ./cmd/forum-migrate up
go run ./cmd/forum-migrate status

# 2. Run the HTTP API (in a terminal)
$env:DATABASE_URL="postgres://forum_app_login:pass@localhost:5432/forum?sslmode=disable"
$env:FORUM_ERASURE_DATABASE_URL="postgres://forum_worker_login:pass@localhost:5432/forum?sslmode=disable"
$env:CORE_URL="http://localhost:8080"
$env:FORUM_SERVICE_TOKEN="dev-forum-service-token"
$env:FORUM_CALLBACK_TOKEN="dev-forum-callback-token"
$env:DEV_AUTH="1"
go run ./cmd/forum

# 3. Run the background worker (in another terminal)
$env:FORUM_WORKER_DATABASE_URL="postgres://forum_worker_login:pass@localhost:5432/forum?sslmode=disable"
go run ./cmd/forum-worker

# 4. Unit tests (no DB required)
go test -v ./internal/forum/... ./internal/forummigrate/... ./internal/forumworker/...

# 5. Live PostgreSQL migration/RLS & F1-F7 end-to-end tests
$env:FORUM_TEST_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_rls_test?sslmode=disable"
$env:FORUM_E2E_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_e2e_test?sslmode=disable"
go test -v -count=1 ./internal/forummigrate/... ./internal/forum/...
```

## Open assumptions before production

- Confirm retention periods for closed threads/grievances and `staff_note` audience rules.
- Provision separate DB login roles for `forum_app` and `forum_worker` (neither owns tables or bypasses RLS).
- Test end-to-end against a real OIDC broker, live S3/MinIO bucket, and live Core API process.
- Confirm whether `POST /forum/api/v1/internal/notes` is needed and lock Core's rejection-job contract.
