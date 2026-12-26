# Forum Migrations & Worker (`cmd/forum-migrate`, `cmd/forum-worker`)

Covers Person A's deliverables from `forums-api-plan.md`: schema/migrations,
PostgreSQL roles & RLS, durable outbox delivery, attachment purging, and
retention cleanup.

## Database roles

| Role | Purpose | Privileges |
|---|---|---|
| Migration owner | Runs `cmd/forum-migrate` | Owns tables/functions; never used at runtime |
| `forum_app` | Used by `cmd/forum` | Subject to RLS; cannot read `outbox`, write `thread_event`, delete rows, update `attachment.scan_status`, or execute `forum_anonymise_user`/`forum_cleanup_expired` |
| `forum_worker` | Used by `cmd/forum-worker` (and `FORUM_ERASURE_DATABASE_URL`) | Sees all rows; claims/updates `outbox`; updates `attachment.scan_status`; executes `forum_anonymise_user` and `forum_cleanup_expired` |

## Migrations (`forum/migrations/`)

1. `20261216000000_baseline.sql` — IST timezone, roles, `forum_uid()`, `forum_has()`, `forum_is_worker()`
2. `20261216000100_types.sql` — `thread_type` reference data
3. `20261216000200_forum_user.sql` — display-name cache (no legal names)
4. `20261216000300_thread.sql` — `thread`, `reply`, `attachment`, `thread_event`, `outbox`, triggers
5. `20261216000400_rls.sql` — RLS policies and handler/visibility functions
6. `20261216000500_cleanup.sql` — `forum_cleanup_expired()`, `forum_anonymise_user(uuid)`
7. `20261227000100_hardening.sql` — fixes:
   - `thread_before_insert()` checks `NOT FOUND` for missing/invisible `post_report` targets (returns `23514` instead of `55000`).
   - `reply_before_update()` restricts `reply.status` changes to handlers.
   - Adds `attempts`, `next_attempt_at`, `locked_at`, `last_error`, `idempotency_key` + `outbox_claim_idx` to `outbox`.
   - Adds `forum_idempotency_key` table for multi-replica POST retries (`FORUM_DB_IDEMPOTENCY=1`).

## Commands

```powershell
# Forum-only migration runner (refuses Core/search directories)
$env:FORUM_DATABASE_URL="postgres://owner:pass@localhost:5432/forum?sslmode=disable"
go run ./cmd/forum-migrate create
go run ./cmd/forum-migrate up
go run ./cmd/forum-migrate status
go run ./cmd/forum-migrate down
# Drop only allowed when APP_ENV=development

# Background worker (sets ROLE forum_worker)
$env:FORUM_WORKER_DATABASE_URL="postgres://worker_login:pass@localhost:5432/forum?sslmode=disable"
$env:CORE_URL="http://localhost:8080"
$env:FORUM_SERVICE_TOKEN="dev-forum-service-token"
# Optional S3 attachment bucket for attachment.purge deletions:
# FORUM_S3_ENDPOINT, FORUM_S3_BUCKET, FORUM_S3_ACCESS_KEY, FORUM_S3_SECRET_KEY
go run ./cmd/forum-worker
```

## Outbox payload & retry contract

- Trigger-created rows:
  - `thread.created`: `{"ref", "type"}` → notifies assignee if set.
  - `thread.status`: `{"ref", "from", "to"}` → notifies author, participants, assignee.
  - `thread.assigned`: `{"ref", "to"}` → notifies new assignee.
  - `thread.reply`: `{"reply_id", "by"}` → notifies author, participants, assignee (excluding `by`). Internal replies never insert outbox rows.
  - `attachment.purge`: `{"storage_key"}` → deletes object from attachment store.
- Claiming uses `FOR UPDATE SKIP LOCKED` with a lease (`2m` default) so multiple workers never race and crashed workers release claims.
- Delivery to Core `POST /internal/notices` derives a deterministic UUID `Idempotency-Key` per `(outbox.idempotency_key, recipient_id)`.
- Transient errors increment `attempts` and apply bounded exponential backoff (`5s` base, `15m` max, `8` max attempts). Exhausted rows stay `sent_at IS NULL` with `last_error` logged for inspection.
- `forum_cleanup_expired()` runs hourly (`FORUM_WORKER_CLEANUP_INTERVAL`), queuing `attachment.purge` before deleting expired closed threads and removing sent outbox rows older than 30 days.

## Worker environment variables

| Variable | Default | Purpose |
|---|---|---|
| `FORUM_WORKER_DATABASE_URL` (or `DATABASE_URL`) | required | PostgreSQL DSN for `forum_worker` |
| `CORE_URL` | required | Core API base URL |
| `FORUM_SERVICE_TOKEN` | required | Outbound service bearer token |
| `CORE_TIMEOUT` | `5s` | Per-request Core timeout |
| `FORUM_WORKER_POLL_INTERVAL` | `5s` | Outbox poll interval |
| `FORUM_WORKER_CLEANUP_INTERVAL` | `1h` | `forum_cleanup_expired()` interval |
| `FORUM_WORKER_BATCH_SIZE` | `20` | Max outbox rows claimed per pass |
| `FORUM_WORKER_MAX_ATTEMPTS` | `8` | Retry cap before dead-lettering |
| `FORUM_S3_*` | optional | Enables `attachment.purge` S3 deletions |

## Tests

```powershell
# Unit tests (no DB required)
go test -v ./internal/forummigrate/... ./internal/forumworker/...

# Full live migration cycle (up -> down all -> up) + RLS & least-privilege tests
$env:FORUM_TEST_DATABASE_URL="postgres://owner:pass@localhost:5432/forum_rls_test?sslmode=disable"
go test -v -run TestMigrationsAndRLSLive ./internal/forummigrate/...
```
