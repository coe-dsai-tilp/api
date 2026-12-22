# Handover: api, `final-api` at b1b7ab2

Date: 2026-12-22.
Spec: `commons`, branch `develop`, commit efb7e51.
No release or deployment exists yet.

## Where things stand

- The API was audited against `commons`. Full findings are in
  [docs/audit/audit-log-20261222-130454.md](docs/audit/audit-log-20261222-130454.md).
- `go vet` is clean and `go test ./...` passes, on a seeded and an unseeded
  database.
- One High finding is open (H6).

| Severity | Resolved | Unresolved |
|----------|----------|------------|
| High | 7 | 1 |
| Medium | 21 | 16 |
| Low | 2 | 7 |
| Bad input 500s (one row) | 1 | 0 |
| **Total** | **31** | **24** |

## Commits of this round

| Commit | What |
|--------|------|
| `1c53057` | Small fixes: broken paths, notice leak, privacy calls, spec mismatches |
| `bf53c13` | `POST /courses/search`, the `/role-grants/search` body, unused code and migrations removed |
| `3c21ba3`, `dfb5954` | Audit log: resolved and unresolved, with counts |
| `b1b7ab2` | Merge of `f284328` ("Add remaining changes") from the remote |

## Run the tests

The integration tests skip without `TEST_DATABASE_URL`, and `go test` still
reports success. Use a new database:

```sh
export DATABASE_URL='postgres://postgres@localhost:5432/commons_test?sslmode=disable'
go run ./cmd/migrate create
go run ./cmd/migrate up
TEST_DATABASE_URL="$DATABASE_URL" go test -count=1 ./...
```

## Before you run it

- `20261221000400` was edited in place. Drop and recreate a local database that
  applied the old one.
- `DEV_AUTH=1` now works only with `APP_ENV=development`.
- Seeding again no longer updates the demo `consent_notices`.

## Open, in suggested order

1. **Decisions, mostly for `commons`.** What `user.read` means at Org scope
   (M8). Audit action and object names missing from api.md (M17, M31).
2. **H6.** A schedule patch on a public Run moves the public pointer with no
   files under it. It needs a worker and a design step.
3. **Worker Jobs.** Repository access, certificates, notice fan-out, the
   erasure grace period (M15, M19, M26, U1).
4. **Before a shared deployment.** Depth caps, rate limits, CORS and headers,
   secrets and migration tool safety (M22 to M24, M28, M29). Course search is
   public and has no depth cap or rate limit.

## Choices to confirm

The spec does not settle these. The audit log lists them all. The main ones:

- Suspend without permission answers 404 (approved).
- Ending an ended grant gives 409.
- Course search sorted by `starts_at` uses the earliest matching Run.

## The incoming commit `f284328`

Worth raising with its author:

- It added `node_modules/`, `api.exe` and `server.log`. These belong in
  `.gitignore`. No JWT-shaped token was found in the log. It was not checked
  for other secrets.
- `gen_token.py` holds a test login for a local Keycloak, and the scripts use
  paths from one machine.
- Its README section sits inside a code block, so it renders wrongly.
- It reports 156/156 Newman tests passing. That was before the fixes above.
  Postman has not been run since. Its two search requests already use the
  `filter` body.

## Not checked

A real OIDC broker, a real S3 store, any worker, load, pgdb, Postman and
`scripts/demo.sh`.
