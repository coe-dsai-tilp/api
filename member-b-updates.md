# Member B implementation — updates

This note records what was implemented and fixed for Member B's scope
(uploads, revisions, jobs, question bank, progress, completion and
certificates — 22 endpoints). It replaces the old `member-b.md` task list.
For the shared rules, setup and layout, see [README.md](README.md).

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
  job kind (`20261221000200`) and certificates/`certified` status
  (`20261221000300`), to move to commons after Core review.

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

## Verification

- `go vet ./...` — passes.
- `go test ./...` — passes.
- The HTTP integration tests in `internal/server` are skipped without a
  migrated `TEST_DATABASE_URL` database. None was available on this
  machine (no sibling `../commons` migrations and no pgpass), so
  end-to-end behaviour against PostgreSQL still needs that run.

## Assumptions taken in this pass

- `parts_received` for a `complete` upload is reported as all parts,
  since completion only succeeds when every part was received.
- The main [README.md](README.md) "What works" table already listed
  these areas as implemented, so it was left unchanged.
