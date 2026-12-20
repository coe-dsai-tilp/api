<<<<<<< HEAD
# commons-api (Go scaffold)

The start of the Core API for the `coe-dsai-tilp/commons` MOOC platform design.
It follows `docs/api.md` and `docs/api-internal.md` in that repo. It uses only
the Go standard library, so there is nothing to download.

## What works now

| Part | What it does | Docs it follows |
|------|--------------|-----------------|
| `internal/httpx` | Problem+json errors with the stable `type` list, request ids, IST-only time type, signed cursor pagination, `ETag` and `If-Match`, access log, panic recovery, client IP from a configured header | `api.md` section 1 |
| `internal/auth` | Bearer token check (RS256 with the issuer's JWKS keys), the per-call User rules, the on-boarding gate, the recent sign-in check | `api.md` section 2 |
| `internal/identity` | The User model and a store interface, with an in-memory store | `data-model.md`, User |
| `internal/users` | `GET /api/v1/users/me` | `api.md` sections 3 and 5.1 |
| `internal/authz` | The interface for the permission check (no implementation yet) | `api.md` section 2 |
| `GET /healthz` | Liveness | `api.md` section 2 |

## What does not exist yet

- **No database.** Users live in memory and vanish at restart. The next step is a
  PostgreSQL store (`pgx`, `sqlc`) over `src/migrations/` in the docs repo.
- **No permission check.** `access_check()` is not in the migrations yet
  (`HANDOVER.md`, "Pending in src/"). `internal/authz` holds only the interface.
- **`grants`, `notices` and `onboarding.consent_notices`** in `GET /users/me` are
  empty lists until their tables and the platform setting are read.
- **Every other endpoint** of `api.md` section 5.
- The JWT code is tested against a local fake JWKS server, not against a real
  Keycloak.

## Requirements

Go 1.24 (that is what `go.mod` says, and what it was built and tested with).

## Run it

```sh
# 1. Run the tests (optional but quick)
go test ./...

# 2. Start in demo mode
DEV_AUTH=1 go run ./cmd/api
# or: make run
```

It listens on `:8080`. `DEV_AUTH=1` accepts unsigned tokens of the form
`dev:<name>` and seeds three users:

| Token | User |
|-------|------|
| `dev:asha` | Active, on-boarding finished |
| `dev:sam` | Suspended |
| `dev:gone` | Erased |
| `dev:anything` | A new User, made at first sign-in, on-boarding not finished |

`DEV_AUTH=1` is for local demos only. Never set it in a deployment.

### Try it

```sh
curl -si localhost:8080/healthz

# no token -> 401 problem+json
curl -si localhost:8080/api/v1/users/me

# bad token -> 401 with WWW-Authenticate: Bearer error="invalid_token"
curl -si -H 'Authorization: Bearer nope' localhost:8080/api/v1/users/me

# signed in -> 200, a strong ETag, every time in +05:30
curl -si -H 'Authorization: Bearer dev:asha' localhost:8080/api/v1/users/me

# suspended User may still read their own profile -> 200
curl -si -H 'Authorization: Bearer dev:sam' localhost:8080/api/v1/users/me

# erased User -> 410 user-erased, even on their own profile
curl -si -H 'Authorization: Bearer dev:gone' localhost:8080/api/v1/users/me

# first sign-in makes a User with a friendly display name, not on-boarded yet
curl -s -H 'Authorization: Bearer dev:newbie' localhost:8080/api/v1/users/me

# your own request id is kept (8 to 64 characters of A-Z a-z 0-9 _ -)
curl -si -H 'X-Request-Id: demo-request-001' localhost:8080/healthz | grep -i request-id
```

Add `| python3 -m json.tool` (or `| jq`) to a call to pretty-print the body.

### Run against a real identity provider

```sh
export OIDC_ISSUER=https://broker.example/realms/commons
export OIDC_AUDIENCE=commons-api
export OIDC_JWKS_URL=https://broker.example/realms/commons/protocol/openid-connect/certs
export CURSOR_SECRET=$(openssl rand -hex 32)      # keeps cursors valid across restarts
export EMAIL_PATTERN='^[^@]+@example\.ac\.in$'    # the email_pattern setting, optional
export CLIENT_IP_HEADER=CF-Connecting-IP          # optional
go run ./cmd/api
```

The issuer must give RS256 tokens with `sub`, `email`, `email_verified`, `exp`
and `aud`. `auth_time` is needed only for calls that demand a recent sign-in.

## Layout

```
cmd/api/main.go        start-up, wiring, graceful shutdown
internal/config        environment variables
internal/httpx         shared HTTP rules (errors, time, pagination, ETag, middleware)
internal/auth          token check and the per-call User rules
internal/identity      User model, store interface, in-memory store
internal/authz         permission check interface
internal/users         /users endpoints
internal/server        routes and middleware order
```

To add an endpoint: write the handler in its package, then register it in
`internal/server/server.go` behind `authn(auth.RequireAuth(...))`. Every
endpoint outside `/users/me` also goes behind `auth.RequireOnboarded`.

## Presenting it (about 5 minutes)

1. **The task.** Build the Core API from the design docs. The docs are the
   authority: `api.md` for the API, `data-model.md` for the tables. Show the
   repo's `docs/api.md` section 1 and 2 for a few seconds.
2. **What I built first, and why.** The rules every endpoint shares, so later
   endpoints cannot get them wrong: errors, IST time, auth, the User rules.
3. **Live demo** (start the server first, with `DEV_AUTH=1`):
   - No token gives 401 with a `type` that clients can branch on.
   - `dev:asha` gives the User object. Point at the `+05:30` times and the `ETag`.
   - `dev:sam` (suspended) can read their profile; `dev:gone` (erased) gets 410.
   - `dev:newbie` is created at first sign-in with a default display name.
4. **Show the tests.** Run `go test ./...`. Mention that they cover the token
   attacks (algorithm `none`, wrong issuer or audience, a payload changed after
   signing, expired tokens) and each User status rule.
5. **What is next.** PostgreSQL store, `access_check()` migration and checker,
   then `PATCH /users/me`, on-boarding and consents, then roles and grants.
   Say plainly that the data is in memory today.

Likely questions:

- *Why no framework or libraries?* The standard library covers routing, JSON and
  crypto here. It also keeps the first version easy to read. A library such as
  `pgx` comes in with the database.
- *Is the login real?* The token check is real RS256 with the issuer's keys.
  `DEV_AUTH` only exists to demo without an identity provider.
- *Why 404 for hidden resources?* The docs decide that (`api.md` section 1).
  The helper for it arrives with the first resource endpoints.

## Assumptions to confirm with your lead

These come from points the docs mark `_(assumed)_` or leave open:

- The User row is made at first sign-in, with the email checks first. The docs
  say a default display name is made "when the User row is made" but not where.
- Default page size 20, hard ceiling 100, cursor lifetime 24 hours.
- The problem type base `https://commons.example/problems/` is a placeholder.
- The `max_limit` name in the 422 body for a too large `limit`. The docs list
  its naming as an open gap.
- The default display name is simplified: no matching initials yet.
- Where this Go code lives (this repo, a folder in the docs repo, or its own repo).
=======
# api
>>>>>>> origin/master
