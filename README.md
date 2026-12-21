# api

The Core API of the commons MOOC platform, in Go.

The design is in the [commons](https://github.com/coe-dsai-tilp/commons)
repository, branch `develop`. Those documents are the authority, and this code
follows them:

- `docs/api.md`: the API (conventions, flows, endpoints)
- `docs/data-model.md` and `src/migrations/`: the database
- `docs/api-internal.md` and `docs/services-split.md`: how services fit together

Section numbers in code comments (such as "api.md section 5.1" or "flow 4")
point into those files.

## What works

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

## Run it locally

Needs Go 1.26 or later and PostgreSQL 16 or later. Clone `commons` next to
this repository, so the migrations are at `../commons/src/migrations`:

```
some-folder/
  commons/   (branch develop)
  api/
```

Put the database password in a password file rather than in the URL. On
Windows it is `%APPDATA%\postgresql\pgpass.conf`, on Linux and macOS
`~/.pgpass` (mode 0600), with one line and a Unix line ending:

```
localhost:5432:*:postgres:YOUR_PASSWORD
```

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
