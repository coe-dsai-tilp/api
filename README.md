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
| Permissions | `access_check()` in the database over Run, Course, Org and platform scopes; `GET /users/me/permissions?names=` | section 2, api-internal.md section 4 |
| Identity | `GET /users/me`, `PATCH /users/me`, `POST /users/me/onboarding`, `GET /users/me/display-name-suggestions` | section 5.1 |
| Catalogue | `GET /orgs`, `/orgs/{id}`, `/orgs/{id}/courses`, `/courses`, `/courses/{course}`, `/courses/{course}/runs`, `/courses/{course}/runs/{rrr}`, `/runs/{run}` | sections 5.3, 5.4 |
| Run lifecycle | `POST /courses/{course}/runs`, `GET /runs`, `PATCH /runs/{run}`, `POST /runs/{run}/{submit,approve,reject,archive,suspend,restore}` | section 5.4 |
| Content | `GET /runs/{run}/items`, `/items/{item_id}`, `/items/{item_id}/files` | flow 3, section 5.6 |
| Enrolment | `POST /runs/{run}/enrolments`, `GET /users/me/enrolments`, `GET /enrolments/{id}`, `POST /enrolments/{id}/withdraw`, progress and completion calls, completed courses, withdrawals and certificates | flow 4, section 5.7 |
| Uploads and revisions | Upload lifecycle, run revisions, and schedule | flow 2, section 5.5 |
| Question bank and jobs | Question bank build and read calls, `GET /jobs/{id}` | section 5.5 |
| Platform | `GET /settings`, `GET` and `PUT /settings/{key}`, `POST /audit-events/search`, `GET /audit-events` | section 5.9 |
| Internal services | `GET /internal/runs/{run}/scope`, `POST /internal/notices`, `GET /internal/gated-auth` | api-internal.md section 4 |

Not built yet: role and grant administration, organization and course writes,
and guardian messages for minors (the email
path is not designed yet, audit finding C-09). The endpoint groups listed above
are implemented in this checkout; database integration coverage still needs a
migrated `TEST_DATABASE_URL` database.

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
| `CONTENT_HOST` | none | Gated content origin; set with `CONTENT_TOKEN_SECRET` |
| `CONTENT_TOKEN_SECRET` | none | At least 32 bytes; signs short-lived gated content URLs |
| `INTERNAL_SERVICE_TOKENS` | none | JSON object of service name to bearer token, for example `{"forum":"...","content-host":"..."}` |
| `PROBLEM_BASE` | `https://commons.example/problems/` | Prefix of problem `type`s. A placeholder until release |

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

## Assumptions

- Core's `notice` table has the `forum` kind enabled. The internal Forum
  endpoint inserts the same `user_id`, `kind`, and `text` fields read by
  `GET /users/me`.
- Configure separate bearer credentials for Forum and the content host with
  `INTERNAL_SERVICE_TOKENS`; these routes reject calls when their credential
  is not configured.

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
internal/audit   AuditEvents
internal/server  routes
```

To add an endpoint, write the handler as a `web.HandlerFunc` (return a
`*web.Error` for a problem) and register it in `internal/server/server.go` with
its policy: `auth.PublicRead`, `auth.SignedIn`, `auth.Onboarded` or
`auth.PrivacyCall`.

## Pending in commons

`db/migrations/20261220000000_api_pending_core.sql` holds three items that
commons `HANDOVER.md` lists as "Pending in src/":

- `app_user.display_name` (data model, User, note 5)
- `app_user.guardian_email` (data model, User)
- `access_check()` (services-split.md section 1)

They belong in `commons/src/migrations`. Once commons has them, delete the file
here.

The following endpoint migrations also need to move to `commons/src/migrations`
after Core review: `20261221000200_api_qb_build_job_kind.sql` adds the
documented `qb.build` job kind, and `20261221000300_api_certificates.sql` adds
the certificate read model and `certified` enrolment status.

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
- Certificate records use the local stop-gap `certificate` table with `id`,
  `enrolment_id`, `serial`, `issued_at`, and `s3_key`. Certificate issuing is a
  worker responsibility and is not implemented by these endpoints.
