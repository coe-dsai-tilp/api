# Forum HTTP Service (`cmd/forum`)

Standalone HTTP service for the forum API (`/forum/api/v1`). It has its own
database, auth boundary, and Core client. It never reads or writes Core's
database.

## Routes

| Method & Path | Auth | Notes |
|---|---|---|
| `GET /healthz`, `GET /readyz` | Public | Liveness / readiness (`503` if DB/deps unavailable) |
| `GET /forum/api/v1/thread-types` | Public | Reference thread types (`Cache-Control: public, max-age=300`) |
| `GET /forum/api/v1/me/capabilities` | Bearer | Optional `?run=`. Suspended users receive `create: ["grievance"]` |
| `POST /forum/api/v1/threads` | Bearer | Supports `Idempotency-Key` (UUID). Sets `Location` and `ETag` |
| `GET /forum/api/v1/threads` | Bearer | Signed cursor pagination (`limit`, `cursor`) + filters (`type`, `run`, `status`, `q`) |
| `POST /forum/api/v1/threads/search` | Bearer | Same as `GET /threads`, parameters in JSON body |
| `GET /forum/api/v1/threads/{thread}` | Bearer | Accepts UUID or ref (`DIS-2026-000001`). Sets `ETag` |
| `PATCH /forum/api/v1/threads/{thread}` | Bearer | Requires `If-Match`. Author-only on open discussions |
| `POST /forum/api/v1/threads/{thread}/status` | Bearer | Requires `If-Match`. Resolution required for `resolved`/`dismissed` |
| `POST /forum/api/v1/threads/{thread}/assign` | Bearer | Requires `If-Match`. Handler-only |
| `PUT /forum/api/v1/threads/{thread}/participants` | Bearer | Requires `If-Match`. Handler-only, UUIDs deduplicated, max 10 |
| `GET /forum/api/v1/threads/{thread}/events` | Bearer | Handler-only, signed cursor pagination |
| `GET /forum/api/v1/threads/{thread}/replies` | Bearer | Signed cursor pagination; internal replies hidden from non-handlers |
| `POST /forum/api/v1/threads/{thread}/replies` | Bearer | Supports `Idempotency-Key`. Sets `Location` and `ETag` |
| `PATCH /forum/api/v1/replies/{id}` | Bearer | Requires `If-Match`. Author-only |
| `POST /forum/api/v1/replies/{id}/status` | Bearer | Requires `If-Match`. Handler-only; `removed` is terminal |
| `GET /forum/api/v1/threads/{thread}/attachments` | Bearer | Metadata only (no download URLs for pending/blocked files) |
| `POST /forum/api/v1/threads/{thread}/attachments` | Bearer | Supports `Idempotency-Key`. Returns short-lived signed PUT URL |
| `GET /forum/api/v1/attachments/{id}` | Bearer | Includes signed GET URL only when `scan_status == "clean"` |
| `GET /forum/api/v1/attachments/{id}/download` | Bearer | `409` pending, `403` blocked, `200` with signed URL when clean |
| `POST /forum/api/v1/internal/erasures` | Callback token | Calls `forum_anonymise_user($1::uuid)`; supports `Idempotency-Key` |

`POST /forum/api/v1/internal/notes` is **deferred** until Core's rejection-job
contract and idempotency behavior are confirmed (see `forums-api-plan.md`).

## Environment variables

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `DATABASE_URL` | Yes | — | Forum PostgreSQL DSN (runtime sets `ROLE forum_app`) |
| `FORUM_ERASURE_DATABASE_URL` | Recommended | `DATABASE_URL` | DSN using `forum_worker` role for `forum_anonymise_user` |
| `CORE_URL` | Yes | — | Core base URL (user calls use `/api/v1/*`; internal calls use root `/internal/*`) |
| `FORUM_SERVICE_TOKEN` | Yes | — | Outbound bearer token for Core service calls |
| `FORUM_CALLBACK_TOKEN` | Recommended | `FORUM_SERVICE_TOKEN` | Inbound bearer token for Core -> forum callbacks |
| `OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_JWKS_URL` | Unless `DEV_AUTH=1` | — | OIDC RS256 verification |
| `DEV_AUTH` | No | `0` | Set to `1` only outside `APP_ENV=production` |
| `APP_ENV` | No | — | Set to `production` to enforce secrets and disable `DEV_AUTH` |
| `FORUM_ADDR` | No | `:8090` | HTTP listen address |
| `CORE_TIMEOUT` | No | `3s` | Per-request timeout for Core calls |
| `CURSOR_SECRET` | Prod | local default | ≥32 chars HMAC secret for signed cursors |
| `PROBLEM_BASE` | No | `https://commons.example/problems/` | RFC 9457 `type` prefix |
| `CORS_ORIGINS` | No | empty | Comma-separated allowed browser origins |
| `FORUM_S3_ENDPOINT`, `FORUM_S3_BUCKET`, `FORUM_S3_ACCESS_KEY`, `FORUM_S3_SECRET_KEY` | For attachments | — | Dedicated S3/MinIO bucket & credentials |
| `FORUM_S3_REGION` | No | `us-east-1` | SigV4 region for attachment bucket |
| `FORUM_ATTACHMENT_MAX_BYTES` | No | `10485760` (10 MiB) | Max allowed attachment size |

## Run & test

```powershell
# Unit, mocked-Core, and handler tests (no DB required)
go test -v ./internal/forum/... ./cmd/forum/...

# Build
go build ./cmd/forum

# Run locally
$env:DATABASE_URL="postgres://forum_app_login:pass@localhost:5432/forum?sslmode=disable"
$env:FORUM_ERASURE_DATABASE_URL="postgres://forum_worker_login:pass@localhost:5432/forum?sslmode=disable"
$env:CORE_URL="http://localhost:8080"
$env:FORUM_SERVICE_TOKEN="dev-forum-service-token"
$env:FORUM_CALLBACK_TOKEN="dev-forum-callback-token"
$env:DEV_AUTH="1"
go run ./cmd/forum
```

## Contracts for Person A (DB, migrations & worker)

- **RLS session context:** Every user transaction sets
  `forum.user_id` and `forum.grants` (JSON array of
  `{"permission","scope_type","scope_id"}`) via `set_config(..., true)`.
- **Erasure grant:** `forum_anonymise_user(uuid)` is currently granted only to
  `forum_worker`. Supply `FORUM_ERASURE_DATABASE_URL` or update grants if Core
  callbacks should run on the app pool.
- **Idempotency:** Currently uses `MemoryIdempotencyStore` (24h TTL, single
  process). Swap in a DB-backed `IdempotencyStore` once a forum idempotency
  table migration exists.
- **Outbox & Core Notices:** `Core.SendNotice(ctx, idempotencyKey, userID, ref)`
  is implemented and calls `POST /internal/notices` with `Idempotency-Key`
  expecting `201 Created`, ready for `cmd/forum-worker`.
