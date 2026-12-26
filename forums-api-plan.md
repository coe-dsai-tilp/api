# Forum API implementation plan

## Goal

Build the forum as a separate HTTP service in this repository, without adding
forum business routes to the Core API. The forum will have its own database,
auth boundary, process, and `/forum/api/v1` API. It will use Core only through
the documented user, permission, Run-scope, Notice, and erasure calls.

The starting contract is the draft in `commons/develop`:

- `docs/forum/README.md`
- `docs/forum/api.md`
- `docs/forum/data-model.md`
- `docs/forum/migrations.md`
- `docs/forum/scenarios/F1` through `F7`
- `src/forum/api/api.json`
- `src/forum/migrations/`

The draft explicitly says it is not yet decided or built. Treat assumptions as
review items; do not silently turn them into permanent behavior. In particular,
confirm forum hosting/base path, grievance and retention rules, note audiences,
attachment storage, and suspended-user behavior before production deployment.

## Scope

Implement the draft API surface:

| Area | Calls |
|---|---|
| Threads | `POST /threads`, `GET /threads`, `GET /threads/{thread}`, `PATCH /threads/{thread}`, `POST /threads/search`, status, assign, participants, events |
| Replies | List/create replies, edit a reply, change reply status |
| Attachments | Create upload and read/download attachment |
| Reference | `GET /thread-types`, `GET /me/capabilities` |
| Core callback | `POST /internal/erasures` |

Also implement the background work required by the contract: sending forum
Notices from the outbox, cleaning expired records, and deleting purged files.
`POST /internal/notes` is included only if the current Core rejection-job
contract and idempotency behavior can be confirmed; otherwise record it as a
follow-up rather than inventing a contract.

Out of scope: changes to Core's existing public API, forum UI, security
incidents, and storing legal names or Core-owned role grants in the forum DB.

## Proposed layout

```text
cmd/forum/                 service entry point
cmd/forum-migrate/         forum-only migration commands
cmd/forum-worker/          outbox, cleanup, and attachment-purge worker
internal/forum/            handlers, auth, Core client, policy and DB access
forum/migrations/          forum database migrations
```

Keep the service independently configurable and runnable. Reuse shared
packages only where their behavior fits the forum contract; do not reuse Core
request authentication if it requires resolving or writing Core users in the
Core database.

## Implementation phases

### Two-person task split

Use these as workstream labels; replace **Person A** and **Person B** with the
actual names when assigning the work. Keep each person on a separate branch
until the integration checkpoint.

#### Person A — database, RLS, and worker

Owns:

- Review and implement `forum/migrations/` and the forum-only migration runner.
- Own the schema, role grants, trigger behavior, RLS policies, reference data,
  and DB error mapping contract.
- Add migration up/down/reapply checks and RLS tests, including visibility,
  private-thread, internal-reply, ownership, and least-privilege checks.
- Implement `cmd/forum-worker` and the DB-facing outbox/cleanup/purge logic.
- Document database roles, migration commands, worker operation, and required
  database configuration.

Deliver to Person B:

- Stable table/column and transaction-context contract.
- Exact DB error/constraint mapping expected by handlers.
- A test database setup that connects as `forum_app`, plus worker setup as
  `forum_worker`.
- Worker outbox payload contract and retry/claim semantics.

#### Person B — HTTP API, auth, and Core integration

Owns:

- Implement `cmd/forum` and the HTTP service under `internal/forum/`.
- Implement token verification, Core caller/permission/Run-scope client, and
  fail-closed outage behavior.
- Implement thread, search, status, assignment, participants, event, reply,
  attachment, type, capabilities, and erasure routes from the approved
  contract.
- Implement request validation, problem responses, idempotency, ETags, signed
  cursors, and response objects.
- Add handler and mocked-Core tests, plus the API/service run documentation.

Depends on Person A for the DB schema, RLS context fields, and error contract;
Person A depends on Person B for route-created outbox payloads and worker/Core
call expectations. Agree those contracts before either side implements them.

#### Shared ownership and integration checkpoints

Both people:

1. Review the draft assumptions and agree the route/schema/outbox contracts
   before parallel coding.
2. Review each other's security-sensitive changes: RLS and auth/Core boundary.
3. Integrate and run full tests together; fix cross-workstream failures.
4. Complete F1–F7 scenario verification, API documentation, and release
   checklist.

Checkpoint 1: contract, table fields, RLS context, and outbox payloads agreed.
Checkpoint 2: migrations/RLS tests and service/Core-client tests pass
independently.
Checkpoint 3: handlers plus worker pass integration and outage tests together.

### 1. Lock the contract and service boundary

- Compare `api.json` with `api.md`; use the schemas and examples as the route
  contract.
- Record unresolved assumptions in this plan or a linked decision note.
- Define configuration, readiness/health behavior, request IDs, problem
  responses, CORS, timeouts, and deployment identity.
- Keep the forum service token distinct from content/search credentials.

**Exit:** routes, request/response shapes, status codes, and unresolved
decisions are listed before handler implementation.

### 2. Database and migration gate

- Review the six draft migrations for correctness, ordering, role grants,
  trigger security, RLS policies, down migrations, and least privilege.
- Add a forum-only migration runner; never apply Core or search migrations to
  the forum database.
- Add a repeatable throwaway-PostgreSQL check for up, down, clean state, up
  again, and RLS scenarios.
- Ensure the runtime connects as a member of `forum_app` and the worker as a
  member of `forum_worker`; neither runtime role owns tables or bypasses RLS.

**Exit:** migrations and RLS tests pass on a clean database and a migrated
database.

### 3. Authentication and Core integration

- Verify the same OIDC bearer tokens as Core, but do not resolve a user by
  writing to Core.
- Resolve the Core user ID and fresh permissions on each request, with strict
  timeouts and no cross-request permission cache.
- Fetch Run/Course/Org scope before writes that require it.
- Use the forum service credential for display-name lookup, Notice creation,
  and other explicitly allowed service calls.
- Fail closed when Core cannot confirm identity, permissions, or scope. The
  grievance exception for suspended users must match the approved contract.

**Exit:** mocked-Core tests cover success, invalid token, suspended/erased
users, revoked permissions, timeout, malformed responses, and Core outage.

### 4. Core thread and reply APIs

- Implement validated create/read/list/search with visibility filtering before
  client-supplied filters.
- Implement ETags and `If-Match`, signed cursor pagination, and idempotency on
  resource-creating POSTs.
- Implement the allowed status transitions, assignment, participants, and
  handler-only event history.
- Implement reply visibility, internal replies, edit rules, and moderation
  status changes.
- Map database constraint errors to documented problem types without exposing
  SQL or private-thread existence.

**Exit:** scenario tests F1–F5 pass, including cross-user and cross-Run
visibility checks.

### 5. Attachments, erasure, and worker

- Add short-lived signed upload and download URLs, content-type/size limits,
  checksum validation, and scan-state enforcement.
- Add idempotent erasure callback behavior and verify deleted-user display
  names.
- Send outbox rows with retry/backoff and idempotency; clean expired records
  only when retention is configured; purge corresponding objects safely.

**Exit:** tests cover blocked/pending/clean files, retries, duplicate callbacks,
cleanup, and worker outage recovery.

### 6. Finish and release readiness

- Add service README, environment-variable reference, local run instructions,
  API contract validation, and deployment/health notes.
- Run `gofmt`, `go vet ./...`, unit tests, migration/RLS tests, and all
  integration/scenario tests.
- Run the service against local Core and forum databases; verify Core outage
  behavior (F7).
- Review security: RLS, token forwarding, redirects, error details, URLs,
  secrets, and log redaction.

**Exit:** all checks pass; remaining design assumptions and deployment
prerequisites are explicit.

## Acceptance checklist

- [ ] Every route in the approved OpenAPI contract is implemented or explicitly
  deferred with a reason.
- [ ] Forum data is isolated from Core and protected by RLS.
- [ ] Permissions are fresh per request and enforced both in handler logic and
  database policies where applicable.
- [ ] Private threads, internal replies, events, and attachments never leak.
- [ ] All create operations are retry-safe; state changes enforce ETags or
  transition rules as specified.
- [ ] Outbox work is durable, retryable, and observable.
- [ ] F1–F7 and migration/RLS checks pass.
- [ ] Existing Core/search work in the working tree remains untouched.

## Current working-tree note

The `forums` branch is based on `final-api`. Before this plan was requested,
the six draft SQL migrations were copied into `forum/migrations/`; they still
need review and validation. Existing uncommitted Core/search changes are
pre-existing user work and must be preserved.
