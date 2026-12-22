# Implementation updates

This note records what was implemented and fixed for this scope
(uploads, revisions, jobs, question bank, progress, completion and
certificates — 22 endpoints).

Most of the 22 endpoints were already routed and implemented in this
checkout. The work below audited each one against the spec and
fixed the gaps found, rather than rewriting working code.

## What was already in place

| Area | Where | State |
|------|-------|-------|
| Uploads | `internal/uploads` | Create (run and question-bank), put part with `Content-Digest`, get, complete, delete/abort, backed by an S3 multipart store (`internal/uploads/store.go`, MinIO-compatible) |
| Revisions | `internal/revisions` | Create `bundle`/`forge` (202 Job) and `schedule` (201), list (newest first, no manifest), one revision with optional `?include=manifest`, and the current-revision schedule |
| Jobs | `internal/jobs` | `GET /jobs/{id}` for the creator and permitted staff |
| Question bank | `internal/questionbank` | Bank upload creation, build (202 `qb.build` Job), latest version, version list and one version, using the `qb.write` rule in `internal/authz` |
| Progress and certificates | `internal/enrolments` | Progress list and forward-only `PUT`, `POST /enrolments/{id}/complete`, certificate read with a short-lived signed download, and the `/users/me/{certificates,completed-courses,withdrawals}` lists |
| Stop-gap migrations | `db/migrations` | `qb.build` job kind (`20261221000200`, a no-op on current Core, which already allows it), to move to commons after Core review. The certificate stop-gap (`20261221000300`) was deleted in the schema alignment below, because Core now owns the `certificate` table |

## Fixes made in this pass

| Area | Endpoints | Spec |
|------|-----------|------|
| Shared rules | Problem details (RFC 9457), request ids, client IP from a header, IST-only times, signed cursors, `ETag` and `If-Match`, an AuditEvent on every write | api.md section 1 |
| Sign-in | Bearer tokens (RS256, checked against the issuer's JWKS). The User is made at first sign-in with the platform `run_auditor` grant. Suspended, erased and not-on-boarded rules | section 2, flow 1 |
| Permissions | `access_check()` in the database, over the scope chain Run, Course, Org, platform | section 2 |
| Identity | `GET /users/me`, `PATCH /users/me`, `POST /users/me/onboarding`, `GET /users/me/display-name-suggestions` | section 5.1 |
| Catalogue | `GET /orgs`, `/orgs/{id}`, `/orgs/{id}/courses`, `/courses`, `/courses/{course}`, `/courses/{course}/runs`, `/courses/{course}/runs/{rrr}`, `/runs/{run}` | sections 5.3, 5.4 |
| Enrolment | `POST /runs/{run}/enrolments`, `GET /users/me/enrolments`, `GET /enrolments/{id}`, `POST /enrolments/{id}/withdraw` | flow 4, section 5.7 |
| Run lifecycle | `POST /courses/{course}/runs`, `GET /runs`, `PATCH /runs/{run}`, `POST /runs/{run}/submit`, `/approve`, `/reject`, `/archive`, `/suspend`, `/restore` | section 5.4, flow 5 |
| Reading content | `GET /runs/{run}/items`, `GET /runs/{run}/items/{item_id}`, `GET /runs/{run}/items/{item_id}/files?path=` | section 5.6, flow 3 |
| Platform | `GET /settings`, `GET` and `PUT /settings/{key}`, `POST /audit-events/search`, `GET /audit-events` | section 5.9 |
| Internal API | `GET /users/me/permissions`, `GET /internal/runs/{run}/scope`, `POST /internal/notices`, `GET /internal/gated-auth` | api-internal.md section 4 |
| Shared helpers | `Idempotency-Key` on every acting `POST` (`internal/idempotency`), Job rows (`internal/jobs`), the flow 3 read check (`internal/access`), recent sign-in (`internal/reauth`), service credentials (`internal/service`) | section 1, section 2 |

Not built yet: the rest of section 5 (consents, notices, erasure and the
user admin calls, roles and grants, Org and Course writes, uploads, revisions,
jobs, the question bank, progress and certificates), the `user.login` event,
the workers that run the Jobs, and guardian messages for minors (the email path
is not designed yet, audit finding C-09).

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

## Member C endpoints

Merged from the `ekam` branch (and the local Member C work in progress):
consents, notices and erasure (`internal/users/{consents,notices,erasure}.go`),
user administration (`internal/users/admin.go`), roles and grants
(`internal/roles/handlers.go`), and org/course writes
(`internal/catalogue/writes.go`). Integration tests are in
`internal/server/memberc_test.go`. The duplicate local implementations
of the same endpoints that were in the pre-merge stash are preserved in
that stash and in a backup outside the repo; they are not wired in.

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

Then, in Git Bash or any POSIX shell:

```sh
export DATABASE_URL="postgres://postgres@localhost:5432/commons_dev?sslmode=disable"

go run ./cmd/migrate create   # makes the commons_dev database
go run ./cmd/migrate up       # commons migrations, then db/migrations
go run ./cmd/migrate seed     # demo data (development only)

DEV_AUTH=1 go run ./cmd/api   # listens on :8080
```

In PowerShell, set the variables with `$env:DATABASE_URL = "..."` and
`$env:DEV_AUTH = "1"`.

`migrate status` lists what is applied, and `migrate down` rolls back the
latest one. The tool reads dbmate's file format and table, so `dbmate` works
on the same database too.

### Dev tokens

With `DEV_AUTH=1` the API accepts unsigned tokens, so it can be tried without
an identity provider:

| Token | Who |
|-------|-----|
| `dev:<name>` | A user called `<name>`, with a verified email `<name>@example.ac.in`. Made at first use |
| `dev:<name>:unverified` | The same, with an unverified email (on-boarding refuses it) |
| `dev:priya` | From the seed: on-boarded, and `author` of the draft Run `d09-001` |

`DEV_AUTH=1` lets anyone claim any identity. The API refuses to start with it
when `APP_ENV=production`.

```sh
curl -s localhost:8080/api/v1/courses
curl -s -H "Authorization: Bearer dev:asha" localhost:8080/api/v1/users/me
```

`scripts/demo.sh` walks through the whole learner story, one step at a time.

### With a real identity provider

```sh
export OIDC_ISSUER=https://broker.example/realms/commons
export OIDC_AUDIENCE=commons-api
export OIDC_JWKS_URL=https://broker.example/realms/commons/protocol/openid-connect/certs
```

The token must be RS256 and carry `sub`, `email`, `email_verified`, `name` and
`exp`; `given_name`, `azp` and `auth_time` are used when present.

### Other settings

| Variable | Default | Use |
|----------|---------|-----|
| `LISTEN_ADDR` | `:8080` | |
| `CURSOR_SECRET` | random per start | Signs page cursors. Set it (32+ characters) so cursors survive a restart |
| `CLIENT_IP_HEADER` | none | Header with the real client IP behind the edge, such as `CF-Connecting-IP` |
| `PUBLIC_BASE_URL` | none | CDN host, for `public_base` on public Runs |
| `PROBLEM_BASE` | `https://commons.example/problems/` | Prefix of problem `type`s. A placeholder until release |
| `CONTENT_BASE_URL` | `http://localhost:8081` | The content host for gated items. Start URLs point to `<this>/g/start?t=<token>` |
| `CONTENT_TOKEN_SECRET` | random per start | Signs start tokens (32+ characters). The content host's proxy checks them with the same secret |
| `SERVICE_TOKENS` | none | Internal API credentials, one per service: `forum=<token>,content=<token>` (32+ characters each). Unset, every internal call is refused |

## Tests

```sh
go test ./...
```

The HTTP tests in `internal/server` need a migrated database and are skipped
without one:

```sh
TEST_DATABASE_URL="postgres://postgres@localhost:5432/commons_dev?sslmode=disable" go test ./...
```

They make their own Org, Courses, Runs and Users with random names, so they do
not need the seed and can run repeatedly.

## Layout

```
cmd/api          the server
cmd/migrate      applies migrations (dbmate format), loads the seed
db/migrations    stop-gap migrations that belong in commons (below)
db/seed          demo data
internal/web     shared HTTP rules: problems, JSON, ETag, cursors, middleware
internal/ist     IST time rules
internal/auth    token checks, the per-call User rules, route policies
internal/authz   the permission check
internal/identity  the User, first sign-in, display names
internal/users   /users/me
internal/catalogue Orgs, Courses, Runs
internal/enrolments enrolment and withdrawal
internal/runs    the Run lifecycle and its status rules
internal/access  who may read an item (flow 3 decision table)
internal/content the outline, item and file reads, start tokens
internal/platform settings and audit search
internal/internalapi calls from the forum and the content host
internal/jobs    Job rows
internal/idempotency Idempotency-Key
internal/reauth  recent sign-in
internal/service service credentials
internal/audit   AuditEvents
internal/server  routes
```

To add an endpoint, write the handler as a `web.HandlerFunc` (return a
`*web.Error` for a problem) and register it in `internal/server/server.go` with
its policy: `auth.PublicRead`, `auth.SignedIn`, `auth.Onboarded` or
`auth.PrivacyCall`. Register a `POST` that creates, starts a Job or acts with
`act` instead of `route`, so it honours `Idempotency-Key`.

## Pending in commons

`db/migrations/20261220000000_api_pending_core.sql` holds three items that
commons `HANDOVER.md` lists as "Pending in src/":

- `app_user.display_name` (data model, User, note 5)
- `app_user.guardian_email` (data model, User)
- `access_check()` (services-split.md section 1)

`db/migrations/20261221000000_api_pending_notice.sql` adds what
`POST /internal/notices` needs:

- `forum` as a Notice kind (api.md section 3, Notice)
- `notice.ref` and `notice.idempotency_key` _(assumed)_, because the forum
  retries with an `Idempotency-Key` and a service has no User row for the
  `idempotency_key` table

They belong in `commons/src/migrations`. Once commons has them, delete the
files here.

Also needed from commons, not done here:

- A `notice.fanout` Job kind. Until it exists, the Notices for many recipients
  (Run suspend and restore, a change of `consent_notices`) are written in the
  call's own transaction.
- A way for a rejection Notice to link to its forum note (`notice.link`), and
  a Job kind that asks the forum for the note (`POST /internal/notes`). Until
  then a rejection writes the Notice with the reason only.
- The JSON schema of `certificate_rules`. Until then any object is accepted.
- The shape of `manifest.items` in a revision. The API reads
  `{item_id, title, kind, path, flags}` _(assumed)_.

## Assumptions

Points the docs mark _(assumed)_ or leave open, taken as follows:

- A Course page (`GET /courses/{course}`) is public only when the Course has a
  Run in a public status, or the caller holds `course.update`, so unreleased
  Courses stay hidden.
- `email_pattern` unset allows any verified email.
- `consent_notices` is stored as a JSON array in the API's own shape.
- Consent `source` is `app` for a client named `app` or ending in `-app`,
  otherwise `web`.
- The APAAR id accepts letters, digits and hyphens, at most 32, until its
  format is confirmed.
- Catalogue reads are `Cache-Control: public, max-age=60` when anonymous.
- `GET /orgs/{id}` shows `external_ref` only to holders of `org.update`.
- A new Run takes the lowest free code in its Course, from `001`.
- `fork_of` naming a Run that does not exist, or whose repository the caller
  may not read, is `403 forbidden` either way.
- `PATCH /runs/{run}` refuses `null` for `starts_at`, `enrol_opens_at` and
  `enrol_closes_at` once the Run is approved, because its status follows them.
- Rejection Notices go to holders of `author` on the Run at Run, Course or Org
  scope.
- An item with no schedule entry starts with the Run; a Run with no
  `starts_at` puts no gate on it.
- `hidden` in an outline item's `flags` is shown only to staff.
- A public file read by `.../files` returns the CDN URL with `expires_at` a
  day ahead, because SignedUrl requires one. The CDN URL itself does not
  expire.
- Settings are a fixed set of keys, each with its own check. An unknown key is
  `404`. A known key not stored yet is created by `PUT` without `If-Match`.
- Audit search: Course-scope `audit.read` covers the Runs of the Course.
- `GET /users/me/permissions` answers `{items, suspended}`.
- `GET /internal/gated-auth` takes `run`, `rev` and `path` as query
  parameters and the User in `X-Commons-User` (from the cookie the proxy has
  checked), and answers with the key in `X-Commons-S3-Key`. Only the current
  revision is served.
- The forum Notice text is fixed by Core; the forum's `ref` is stored with it.
