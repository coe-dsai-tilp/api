# Handover: api, `final-api` at f3459e6

Date: 2026-12-23.
Spec: `commons`, branch `develop`, commit efb7e51.
No release or deployment exists yet.

**`f3459e6` and this handover are committed, not pushed.**

## Where things stand

- The API was audited against `commons` twice. The current findings are in
  [docs/audit/audit-log-20261222-201315.md](docs/audit/audit-log-20261222-201315.md).
  Details of older open findings are in
  [docs/audit/audit-log-20261222-130454.md](docs/audit/audit-log-20261222-130454.md).
- `go build`, `go vet` and `gofmt` are clean. `go test ./...` passes on a seeded
  and an unseeded database.
- One High finding is open (H6).

| Severity | Resolved | Unresolved |
|----------|----------|------------|
| High | 8 | 1 |
| Medium | 25 | 13 |
| Low | 15 | 1 |
| Bad input 500s (one row) | 1 | 0 |
| **Total** | **49** | **15** |

All 15 unresolved carry over from the previous audit, which left 24 open. Nine
of those are resolved since: M24, M28, M29, L1, L3, L4, L5, L7 and L9. None of
the nine new findings (H9, M35, L10 to L16) is open.

| Severity | Open at the previous audit | Resolved since | Carried over |
|----------|----------------------------|----------------|--------------|
| High | 1 | 0 | 1 (H6) |
| Medium | 16 | 3 | 13 |
| Low | 7 | 6 | 1 (L6) |
| **Total** | **24** | **9** | **15** |

M23 is partly done: only course search has a rate limit.

## Commits since the last handover

| Commit | Who | What |
|--------|-----|------|
| `a6a22f9` | SahilGoyal1401 | "24 bugs rectified": CORS and security headers, course search rate limit, production secrets, migration safety. It did not build |
| `5d19512` | B.V. Raghav | Conflicts repaired |
| `6b985e5` | B.V. Raghav | Audit of a6a22f9 |
| `f3459e6` | B.V. Raghav | Low fixes, build outputs untracked |

## Yours to do

- **Tell the author of `a6a22f9`.** It was committed with conflict markers.
  Their local branch probably still has a different version of this work. If
  they merge or force push it, the conflicts or the older behaviour can come
  back. They should pull `final-api` first.
- **Decide what is next.** The two cheapest fixes named before, the rate
  limiter order (M35) and the seed command in `scripts/demo.sh` (L14), are
  done. A CI step that runs build, vet and tests would have caught that push,
  and is still to do.
- **Push** `final-api` when ready.

## `node_modules/`

- `f284328` committed it, 5743 files. `master` and `develop` do not have it.
- The `.gitignore` entry added by `a6a22f9` did not untrack it.
- `f3459e6` untracks it, with `api.exe` and `server.log`. `package.json` and
  `package-lock.json` stay.
- `origin/final-api` keeps it until `f3459e6` is pushed. It stays in git history
  after that.
- A pull of `f3459e6` deletes these files from a checkout. Run `npm install` to
  get Newman back.

## Run the tests

The integration tests skip without `TEST_DATABASE_URL`, and `go test` still
reports success. There is no CI. Use a new database:

```sh
export DATABASE_URL='postgres://postgres@localhost:5432/commons_test?sslmode=disable'
go run ./cmd/migrate create
go run ./cmd/migrate up
TEST_DATABASE_URL="$DATABASE_URL" go test -count=1 ./...
```

## Before you run it

- `migrate seed` and `migrate drop` need `APP_ENV=development`.
- `DEV_AUTH=1` works only with `APP_ENV=development`, the default.
- `APP_ENV=production` needs `CURSOR_SECRET` and `CONTENT_TOKEN_SECRET`.
- A browser on another origin needs `CORS_ORIGINS`.
- Behind a proxy, set `CLIENT_IP_HEADER`, or all users share one search limit.
- A database that applied the old `20261221000400` (before `bf53c13`) must be
  dropped and created again.

## Open, in suggested order

1. **CI.** Build, vet and test with a database on every push.
2. **Decisions, mostly for `commons`.** What `user.read` means at Org scope
   (M8). Audit action and object names missing from api.md (M17, M31).
3. **H6.** A schedule patch on a public Run moves the public pointer with no
   files under it. It needs a worker and a design step.
4. **Worker Jobs.** Repository access, certificates, notice fan-out, the
   erasure grace period (M15, M19, M26, U1).
5. **Not built.** Forum token on user lookup (M9), `user.login` (M16), guardian
   messages (M18), depth caps (M22), rate limits beyond course search (M23),
   the `certificate_rules` schema, which `commons` does not give (M25).
6. **L6.** A stuck idempotency key after a crash.

## Choices to confirm

The spec does not settle these.

- Suspend without permission answers 404 (approved).
- Ending an ended grant gives 409.
- Course search sorted by `starts_at` uses the earliest matching Run.
- `platform_admin` cannot lose `role.update` (422).
- An upload part gets 10 minutes.
- The schedule shows only the items the outline shows the caller.

## Not checked

A real OIDC broker, a real S3 store, any worker, a CDN, load, pgdb, Postman,
`scripts/demo.sh` and the PowerShell scripts.
