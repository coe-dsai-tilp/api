# Member B implementation — updates

This note records what was implemented and fixed for Member B's scope
(uploads, revisions, jobs, question bank, progress, completion and
certificates — 22 endpoints). It replaces the old `member-b.md` task list.

Most of the 22 endpoints were already routed and implemented in this
checkout. The work below audited each one against the Member B spec and
fixed the gaps found, rather than rewriting working code.

## What was already in place

- Uploads (`internal/uploads`): create (run and question-bank), put part
  with `Content-Digest`, get, complete, delete/abort, backed by an S3
  multipart store (`internal/uploads/store.go`, MinIO-compatible).
- Revisions (`internal/revisions`): create `bundle`/`forge` (202 Job) and
  `schedule` (201), list (newest first, no manifest), one revision with
  optional `?include=manifest`, and the current-revision schedule.
- Jobs (`internal/jobs`): `GET /jobs/{id}` for the creator and permitted
  staff.
- Question bank (`internal/questionbank`): bank upload creation, build
  (202 `qb.build` Job), latest version, version list and one version,
  using the `qb.write` rule in `internal/authz`.
- Progress and certificates (`internal/enrolments`): progress list and
  forward-only `PUT`, `POST /enrolments/{id}/complete`, certificate read
  with a short-lived signed download, and the `/users/me/{certificates,
  completed-courses,withdrawals}` lists.
- Stop-gap migrations in `db/migrations` for the documented `qb.build`
  job kind (`20261221000200`, a no-op on current Core, which already
  allows it), to move to commons after Core review. The certificate
  stop-gap (`20261221000300`) was deleted in the schema alignment below,
  because Core now owns the `certificate` table.

## Fixes made in this pass

- `internal/jobs/jobs.go` — system Jobs with no Run and no creator are
  always `404`; the `qb.write` read fallback now applies only to
  `qb.build` jobs, not to every job that mentions a Course.
- `internal/uploads/handlers.go`
  - Completing an upload past its expiry now returns
    `409 upload-closed` (and marks it expired) instead of completing it.
  - `DELETE` on an already `expired` upload returns `204` again, without
    depending on the S3 multipart upload still existing.
  - Completed uploads report `parts_received` as `1..parts_total` in
    `GET /uploads/{id}` and in the `POST /uploads/{id}/complete` response.
- `internal/revisions/handlers.go` — `bundle`/`forge` revision Jobs now
  write an AuditEvent (`revision.build`), as every other write does. The
  schedule path already mapped the revision-integrity trigger to
  `409 item-ids-in-use` via `internal/db`.
- `internal/enrolments/progress.go`
  - Hidden items now refuse progress (`404`) even for a Run writer, whom
    `access.ResolveItem` would otherwise allow; the item must be current,
    not hidden and readable (`CanReadItem` gate, shared Run lock).
  - When the last non-hidden item is marked `done`, the enrolment moves
    to `completed` and now writes an `enrolment.complete` AuditEvent.
- `internal/questionbank/handlers.go` — the version list and the latest
  version now carry question ids and tags per version (hashes included,
  questions never included), via a shared items loader; a `null` tags
  column renders as `[]` instead of `null`.

## Schema alignment

The API was aligned with `database/pgdb/src/schema.sql` (the Core schema
plus the search layer in `database/pgdb/src/migrations`), and verified
against a fresh database built from it:

- `internal/enrolments/certificates.go` reads `certificate.storage_key`,
  not the old stop-gap `s3_key`. Core's table also carries `signature`
  and a `valid`/`revoked` status. `db/migrations/20261221000300` was
  deleted; no code used its `certified` enrolment status.
- New stop-gap migration `20261221000400_api_audit_and_job_kinds.sql`
  expands the Core CHECK lists to the values the API writes: audit
  actions `revision.build`, `qb.build`, `enrolment.complete` and
  `notice.create`, object types `job` and `notice`, and the Job kind
  `notice.fanout`. Without it those writes failed with a check
  violation (HTTP 500). Move it to commons after Core review.
- `cmd/migrate` now includes `database/pgdb/src/migrations` in its
  default directories when present, so the search tables are part of a
  fresh `migrate up`. That needs PostgreSQL with the pgvector extension
  (for example the `pgvector/pgvector` image); set `MIGRATIONS_DIRS`
  to exclude it on a plain PostgreSQL.
- Kept, because the schema does not have them yet: the pending-Core
  migration (`app_user.display_name`/`guardian_email`, `access_check()`)
  and the API's own `api_idempotency` table (Core's `idempotency_key`
  has a different shape and is not used by this code).

## Verification

- `go vet ./...` — passes.
- `go test ./...` — passes (the HTTP integration tests in
  `internal/server` still skip without `TEST_DATABASE_URL`).
- End-to-end on PostgreSQL: a fresh pgvector database was migrated
  (17 migrations: commons, `db/migrations`, then the pgdb search
  migrations), seeded, and the Postman collection
  (`postman/commons-api.postman_collection.json`, 22 requests) was run
  against the API with `DEV_AUTH=1`. All 22 requests returned the
  expected status. Before the schema alignment, Append revision,
  Build question bank and Complete enrolment returned 500 from the
  audit CHECK lists above; they now return 202/202/200.
- Test setup that is not in the collection: the seeded `dev:priya` was
  granted `author` on the published Run `a3f-0b2`, enrolment was made
  through the API, and two worker outputs were inserted directly
  (a question-bank version row and a certificate row), because the
  workers that produce them are separate services. Uploads ran against
  a local S3-compatible store; the API refuses upload calls without
  one configured.
- Collection notes for whoever runs it next: it has no scripts to
  chain ids between requests, no part/complete steps for the
  question-bank upload, and its Delete upload step runs before Append
  revision with the same `{{upload}}` variable (deleting aborts the
  upload, so Append needs a second upload). Its hard-coded upload
  SHA-256 does not match the part file; the API does not check it at
  create/complete, but `partDigest` must match the file sent.

## Assumptions taken in this pass

- `parts_received` for a `complete` upload is reported as all parts,
  since completion only succeeds when every part was received.
- The audit actions and Job kind the API writes are added to Core's
  CHECK lists by a stop-gap migration (above) instead of renaming the
  audit events in code, so the audit trail keeps the names the
  endpoints already record.