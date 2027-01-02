# Commons Core API — final-api

The Core API of the commons MOOC platform, in Go (`final-api` branch). It implements the
HTTP API described in the `commons` repository (`docs/api.md`, `docs/data-model.md`,
`docs/api-internal.md`); section numbers in code comments point into those documents.

This branch is the merged result of the former `sahil`, `ekam`, and
`feature/a-runs-content-platform` branches (merge commits prefer the feature branch on
conflicts). `develop` and `sahil`/`feature`/`ekam` remote branches were deleted after the
merge.

**Totals:** 86 API endpoints (81 under `/api/v1` + 5 internal service endpoints), plus
`GET /healthz`. By method: 44 GET, 33 POST, 4 PATCH, 4 PUT, 1 DELETE.

## Conventions

| Topic | Rule |
|---|---|
| Errors | RFC 9457 problem details (`application/problem+json`); clients branch on the problem type, never the title |
| Times | IST (Asia/Kolkata), `ist.Time` in JSON |
| Pagination | Signed cursors (`CURSOR_SECRET`); `limit`/`cursor` query or body parameters on list/search calls |
| Retries | POSTs marked `*` below honour `Idempotency-Key` (`internal/idempotency`) |
| Auth | Bearer tokens verified against the issuer (`OIDC_*`), or unsigned `dev:<name>` tokens when `DEV_AUTH=1` (local only, refused unless `APP_ENV=development`) |
| Access | `access_check()` in the database over the scope chain Run → Course → Org → platform; permission names (e.g. `run.write`), never role names, in handlers |
| Audit | An `AuditEvent` is written on every write |
| Jobs | Endpoints that start work insert a queued `job` row in their own transaction. `cmd/worker` runs `revision.build`, `run.rebuild_public`, `run.purge` and `run.rejection_note`. All other kinds stay queued |
| Uploads | S3/MinIO multipart store (`internal/uploads`), configured via `S3_*` variables; upload endpoints refuse calls when no store is configured |

### Access policies used in the tables

| Policy | Meaning |
|---|---|
| PublicRead | Anonymous allowed; suspended users are still refused |
| SignedIn | Valid token, onboarding not required |
| Onboarded | Valid token + finished onboarding |
| PrivacyCall | Answered even for suspended users (`GET /users/me`, permissions, erasure request) |
| Service token | Internal call; bearer token for the named service (`SERVICE_TOKENS`) |

## Operations

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 1 | GET | `/healthz` | Public | Liveness/readiness: pings the database, `{"status":"ok"}` or 503 |

## 5.1 Identity and users — 15 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 1 | GET | `/api/v1/users/me` | PrivacyCall | Current user (`GetMe`) |
| 2 | PATCH | `/api/v1/users/me` | SignedIn | Update own profile (`PatchMe`) |
| 3 | POST | `/api/v1/users/me/onboarding` | SignedIn | Finish onboarding (`Onboard`) |
| 4 | GET | `/api/v1/users/me/display-name-suggestions` | SignedIn | Suggest display names (`Suggestions`) |
| 5 | GET | `/api/v1/users/me/consents` | SignedIn | List consent states (`ListConsents`) |
| 6 | POST | `/api/v1/users/me/consents` * | SignedIn | Grant/withdraw consents (`CreateConsent`) |
| 7 | POST | `/api/v1/users/me/erasure` * | PrivacyCall | Request account erasure; recent sign-in required, starts `user.erasure` job (`RequestErasure`) |
| 8 | GET | `/api/v1/users/{id}` | Onboarded | Get a user (`GetUser`) |
| 9 | POST | `/api/v1/users/search` * | Onboarded | Search users, rate limited per User (`SearchUsers`) |
| 10 | POST | `/api/v1/users/lookup` * | Onboarded, or the forum service token (display names only) | Look up users (`LookupUsers`) |
| 11 | POST | `/api/v1/users/{id}/suspend` * | Onboarded | Suspend a user (`SuspendUser`) |
| 12 | POST | `/api/v1/users/{id}/unsuspend` * | Onboarded | Unsuspend a user (`UnsuspendUser`) |
| 13 | POST | `/api/v1/users/{id}/identity-correction` * | Onboarded | Correct identity fields; recent sign-in required (`IdentityCorrection`) |
| 14 | GET | `/api/v1/users/me/notices` | SignedIn | List my notices (`ListNotices`) |
| 15 | POST | `/api/v1/users/me/notices/{id}/read` * | SignedIn | Mark a notice read (`MarkNoticeRead`) |

## 5.2 Roles and grants — 9 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 16 | POST | `/api/v1/role-grants` * | Onboarded | Create role grants (`CreateGrants`) |
| 17 | GET | `/api/v1/role-grants` | Onboarded | List role grants (`ListGrants`) |
| 18 | GET | `/api/v1/role-grants/{id}` | Onboarded | Get a role grant (`GetGrant`) |
| 19 | POST | `/api/v1/role-grants/search` | Onboarded | Search role grants (`SearchGrants`) |
| 20 | POST | `/api/v1/role-grants/{id}/end` * | Onboarded | End a role grant (`EndGrant`) |
| 21 | GET | `/api/v1/roles` | SignedIn | List roles (`ListRoles`) |
| 22 | GET | `/api/v1/roles/{name}` | SignedIn | Get a role (`GetRole`) |
| 23 | POST | `/api/v1/roles` * | Onboarded | Create a role (`CreateRole`) |
| 24 | PUT | `/api/v1/roles/{name}` | Onboarded | Replace a role (`PutRole`) |

## 5.3 Orgs and courses — 12 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 25 | GET | `/api/v1/orgs` | PublicRead | List orgs (`ListOrgs`) |
| 26 | GET | `/api/v1/orgs/{id}` | PublicRead | Get an org (`GetOrg`) |
| 27 | GET | `/api/v1/orgs/{id}/courses` | PublicRead | List an org's courses (`ListOrgCourses`) |
| 28 | GET | `/api/v1/courses` | PublicRead | List courses (`ListCourses`) |
| 29 | GET | `/api/v1/courses/{course}` | PublicRead | Get a course (`GetCourse`) |
| 30 | GET | `/api/v1/courses/{course}/runs` | PublicRead | List a course's runs (`ListCourseRuns`) |
| 31 | GET | `/api/v1/courses/{course}/runs/{rrr}` | PublicRead | Get a run by course run code (`GetCourseRun`) |
| 32 | POST | `/api/v1/orgs` * | Onboarded | Create an org (`CreateOrg`) |
| 33 | PATCH | `/api/v1/orgs/{id}` | Onboarded | Patch an org (`PatchOrg`) |
| 34 | POST | `/api/v1/orgs/{id}/courses` * | Onboarded | Create a course (`CreateCourse`) |
| 35 | PATCH | `/api/v1/courses/{course}` | Onboarded | Patch a course (`PatchCourse`) |
| 36 | POST | `/api/v1/courses/search` | PublicRead | Search the catalogue (`SearchCourses`) |

## 5.4 Runs and revisions — 14 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 37 | GET | `/api/v1/runs/{run}` | PublicRead | Get a run (`GetRun`) |
| 38 | POST | `/api/v1/courses/{course}/runs` * | Onboarded | Create a run (`Create`) |
| 39 | GET | `/api/v1/runs` | Onboarded | List runs (`List`) |
| 40 | PATCH | `/api/v1/runs/{run}` | Onboarded | Patch a run (`Patch`) |
| 41 | POST | `/api/v1/runs/{run}/submit` * | Onboarded | Submit a run (`Submit`) |
| 42 | POST | `/api/v1/runs/{run}/approve` * | Onboarded | Approve a run (`Approve`) |
| 43 | POST | `/api/v1/runs/{run}/reject` * | Onboarded | Reject a run (`Reject`) |
| 44 | POST | `/api/v1/runs/{run}/archive` * | Onboarded | Archive a run (`Archive`) |
| 45 | POST | `/api/v1/runs/{run}/suspend` * | Onboarded | Suspend a run (`Suspend`) |
| 46 | POST | `/api/v1/runs/{run}/restore` * | Onboarded | Restore a run (`Restore`) |
| 47 | POST | `/api/v1/runs/{run}/revisions` * | Onboarded | Append/schedule a revision (`Create`), starts a `revision.build` job for bundle/forge |
| 48 | GET | `/api/v1/runs/{run}/revisions` | Onboarded | List revisions (`List`) |
| 49 | GET | `/api/v1/runs/{run}/revisions/{rev_no}` | Onboarded | Get one revision, optional `?include=manifest` (`One`) |
| 50 | GET | `/api/v1/runs/{run}/schedule` | PublicRead | Current revision schedule (`Schedule`) |

## 5.6 Reading content (flow 3) — 3 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 51 | GET | `/api/v1/runs/{run}/items` | PublicRead | Run outline (`Outline`) |
| 52 | GET | `/api/v1/runs/{run}/items/{item_id}` | PublicRead | One item (`Item`) |
| 53 | GET | `/api/v1/runs/{run}/items/{item_id}/files` | PublicRead | Item files, `?path=` (`File`) |

Reading is decided by the flow-3 decision table in `internal/access`
(teaser/preview/enrolled/staff rows); anonymous callers are allowed where the table permits.

## 5.7 Enrolment, progress, certificates, jobs, uploads, question bank — 22 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 54 | POST | `/api/v1/runs/{run}/enrolments` * | Onboarded | Enrol in a run (`Enrol`) |
| 55 | GET | `/api/v1/users/me/enrolments` | SignedIn | My enrolments (`ListMine`) |
| 56 | GET | `/api/v1/users/me/completed-courses` | SignedIn | My completed courses (`ListCompleted`) |
| 57 | GET | `/api/v1/users/me/withdrawals` | SignedIn | My withdrawals (`ListWithdrawals`) |
| 58 | GET | `/api/v1/enrolments/{id}` | Onboarded | Get an enrolment (`Get`) |
| 59 | POST | `/api/v1/enrolments/{id}/withdraw` * | Onboarded | Withdraw from a run (`Withdraw`) |
| 60 | GET | `/api/v1/enrolments/{id}/progress` | Onboarded | List progress (`ProgressList`) |
| 61 | PUT | `/api/v1/enrolments/{id}/progress/{item_id}` | Onboarded | Record forward-only progress; hidden items refuse (`ProgressPut`) |
| 62 | POST | `/api/v1/enrolments/{id}/complete` * | Onboarded | Complete an enrolment (`Complete`) |
| 63 | GET | `/api/v1/enrolments/{id}/certificate` | SignedIn | Certificate with signed download (`Certificate`) |
| 64 | GET | `/api/v1/users/me/certificates` | SignedIn | My certificates (`ListCertificates`) |
| 65 | GET | `/api/v1/jobs/{id}` | SignedIn | Get a job; visible to its creator, run writers, or question-bank writers (`Get`) |
| 66 | POST | `/api/v1/runs/{run}/uploads` * | Onboarded | Create a run upload (`CreateRunUpload`) |
| 67 | POST | `/api/v1/courses/{course}/question-bank/uploads` * | Onboarded | Create a question-bank upload (`CreateBankUpload`) |
| 68 | POST | `/api/v1/courses/{course}/question-bank/versions` * | Onboarded | Build a question bank; starts a `qb.build` job (`Build`) |
| 69 | GET | `/api/v1/courses/{course}/question-bank` | Onboarded | Latest question-bank version (`Get`) |
| 70 | GET | `/api/v1/courses/{course}/question-bank/versions` | Onboarded | List question-bank versions (`List`) |
| 71 | GET | `/api/v1/courses/{course}/question-bank/versions/{version_no}` | Onboarded | One question-bank version (`One`) |
| 72 | PUT | `/api/v1/uploads/{id}/parts/{n}` | SignedIn | Put an upload part, `Content-Digest` checked (`PutPart`) |
| 73 | GET | `/api/v1/uploads/{id}` | SignedIn | Get an upload (`Get`) |
| 74 | POST | `/api/v1/uploads/{id}/complete` * | SignedIn | Complete an upload (`Complete`) |
| 75 | DELETE | `/api/v1/uploads/{id}` | SignedIn | Delete/abort an upload (`Delete`) |

## 5.9 Platform — 5 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 76 | GET | `/api/v1/settings` | Onboarded | List settings (`ListSettings`) |
| 77 | GET | `/api/v1/settings/{key}` | Onboarded | Get a setting (`GetSetting`) |
| 78 | PUT | `/api/v1/settings/{key}` | Onboarded | Put a setting (`PutSetting`) |
| 79 | POST | `/api/v1/audit-events/search` | Onboarded | Search audit events (`SearchAudit`) |
| 80 | GET | `/api/v1/audit-events` | Onboarded | List audit events (`ListAudit`) |

## Internal API — 6 endpoints

| # | Method | Endpoint | Access | Purpose |
|---|---|---|---|---|
| 81 | GET | `/api/v1/users/me/permissions` | PrivacyCall | Caller's permissions (`Permissions`) |
| 82 | GET | `/internal/runs/{run}/scope` | Service token `forum` | Run scope chain (`RunScope`) |
| 83 | POST | `/internal/notices` | Service token `forum` | Create a notice (`Notice`) |
| 84 | GET | `/internal/gated-auth` | Service token `content` | Content-host auth subrequest (`GatedAuth`). `X-Commons-S3-Key` is escaped as the path of a URL |
| 85 | GET | `/internal/runs/settings` | Service token `search` | Access settings of several runs, and with `items=true` their lessons and where the files are, for the search indexer (`RunSettings`) |
| 86 | GET | `/internal/permission-holders` | Service token `forum` | Who holds a permission at a place, so that the forum can tell them (`PermissionHolders`) |

`GET /internal/permission-holders?permission=&run=&course=&org=` returns `{"users": [ids]}`: the active
users who hold the permission on that run, course or org, or on the platform. Each id may be left out,
and is not looked up. Only `report.handle`, `run.write`, `grievance.handle`, `note.create`, `note.read`,
`post.moderate` and `infraction.record` may be asked for. It needs pgdb's
`20261230180000_forum_staff_permission_holders`.

`GET /internal/runs/settings` returns `{"checked_at", "runs": [...]}` with `run_id`, `course_id`,
`org_id`, `status`, `access_mode`, `access_audience`, `starts_at` and `current_rev` of each run, in
every status. `?ids=` names up to 100 runs by UUID; without it, all runs come back. Unknown ids are
left out. `?items=true` (needs `ids`) adds the `item_id`, `flags` and `starts_at` of the lessons of the
current revision.

`*` = honours `Idempotency-Key`. Any other path returns a 404 problem (`No such endpoint.`).

## Configuration

| Variable | Purpose | Default |
|---|---|---|
| `LISTEN_ADDR` | HTTP listen address | `:8080` |
| `DATABASE_URL` | PostgreSQL connection URL (required) | — |
| `OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_JWKS_URL` | Token verification (all three, or none) | — |
| `DEV_AUTH=1` | Accept unsigned `dev:<name>` tokens (local only) | off |
| `APP_ENV` | Any value but `development` refuses `DEV_AUTH=1` | `development` |
| `CURSOR_SECRET` | Signs pagination cursors (≥32 chars) | random per start |
| `CONTENT_TOKEN_SECRET` | Signs content start tokens (≥32 chars) | random per start |
| `CONTENT_BASE_URL` | Gated content host origin | `http://localhost:8081` |
| `PUBLIC_BASE_URL` | Public/CDN base URL | — |
| `PROBLEM_BASE` | Prefix for problem type URIs | `https://commons.example/problems/` |
| `CLIENT_IP_HEADER` | Header trusted for the client IP | — |
| `CORS_ORIGINS` | Comma-separated browser origins allowed by the API; security headers are always sent | none |
| `COURSE_SEARCH_RATE_LIMIT` | Fallback course-search requests per minute per client IP. Behind a proxy, set `CLIENT_IP_HEADER`, or all users share one count | `120` |
| `USER_SEARCH_RATE_LIMIT` | Fallback `POST /users/search` requests per minute per signed-in User, counted in each process | `30` _(assumed)_ |
| `SERVICE_TOKENS` | Internal service credentials, `name=token` pairs | — |
| `S3_ENDPOINT`, `S3_REGION` | Upload store endpoint/region | `https://s3.ap-south-1.amazonaws.com`, `ap-south-1` |
| `S3_UPLOADS_BUCKET`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` | Upload store bucket (access key/secret required when set) | unset = uploads disabled |

`cmd/worker` reads `DATABASE_URL`, `PROBLEM_BASE`, the `S3_*` variables above, and:

| Variable | Purpose | Default |
|---|---|---|
| `WORKER_INTERVAL` | How often it does its regular work, from `1s` through `1h` | `1m` |
| `S3_CONTENT_BUCKET` | The bucket for the files of published courses, another one than for uploads | unset = jobs about files stay queued |
| `CLAMD_ADDRESS` | The virus scanner, `tcp://host:port` or `unix:///path` | unset = uploaded courses stay queued |
| `WORKER_DIR` | Where a course is unpacked. Needs 7 GB free for the largest one | the temporary folder |
| `FORUM_URL`, `FORUM_CALLBACK_TOKEN` | Where the note to the authors of a rejected run goes, and the forum's token. Set both or neither. The API no longer reads them | unset = such a Job ends with a warning, and there is no note |

It only needs to read from the uploads bucket, and to read, write, list and delete in the
content bucket.

PostgreSQL 16+ is required. Put the database password in a password file
(`%APPDATA%\postgresql\pgpass.conf` on Windows) rather than in the URL.
In production, `CURSOR_SECRET` and `CONTENT_TOKEN_SECRET` are required and
must be stable across restarts and API instances. For browser clients, set
`CORS_ORIGINS` to exact origins such as `https://learn.example.edu`; wildcard
origins are not supported.

## Run locally

```sh
# Migrations: Core's, from the pgdb repo checked out next to this one
# (../pgdb/src/core/migrations, on its develop branch), or set MIGRATIONS_DIRS
go run ./cmd/migrate up

# API with unsigned dev tokens
DEV_AUTH=1 DATABASE_URL=postgres://postgres@localhost:5432/commons_dev go run ./cmd/api
```

The worker moves runs to their next status when their dates come, and sets the enrolment of a
learner whose end date has passed to `removed`. Without it both keep the old status.
It needs pgdb's `20261227010000_move_due_runs` and `20261227130000_lapsed_enrolments`. Its login only has to be a member of
`commons_worker`, and more than one worker at a time is fine.

Rejecting a run needs pgdb's `20270102150000_rejection_note_job`, so apply it before the API is
updated. The reject call queues the Job, and the worker has the forum make one `staff_note` to the
authors. While the forum is down it tries again for about 20 hours. Then the Job fails, and the
admins get a Notice.

```sh
DATABASE_URL=postgres://postgres@localhost:5432/commons_dev go run ./cmd/worker
```

For uploads, also set `S3_UPLOADS_BUCKET`/`S3_ACCESS_KEY`/`S3_SECRET_KEY` (MinIO works as
the endpoint). Internal endpoints need e.g.
`SERVICE_TOKENS=forum=...,content=...,search=...` and the matching bearer token.

The Postman collection in `postman/commons-api.postman_collection.json` exercises the API
against a local server with `DEV_AUTH=1` and the demo seed (run `postman/qa-setup.sql`
first for the QA folders).

## Course uploads

An author uploads a course as a ZIP and asks for a revision. The worker then does the Job
`revision.build` (`internal/publish`). It needs pgdb's `20270102090000_public_copy`.

1. It fetches the ZIP and compares its SHA-256 with the announced one.
2. It checks and unpacks it (`internal/bundle`), and looks for malware in every file
   (`internal/scan`).
3. It stores the files in a folder of their own for each try, `runs/<run>/<job>-<try>/`, and copies
   those that anyone may read to `public/` and the same folder.
4. It gives each lesson its id, adds the revision and ends the Job, in one transaction.

If anything is wrong, nothing is published, the files are removed, and the author gets a Notice. The
result of the Job lists each lesson with its id, and whether it is `new`, `kept` or `moved`. Authors
should look at that after a rename _(assumed, `items` is not in commons)_.

**Dates.** Those that were set in the UI win over the manifest, for the lesson as a whole, and the
author gets a warning if the manifest has others. All other dates come from the manifest alone. A date
counts as set in the UI if it was changed there: one that is saved again as it was does not.

**Public files.** `run.rebuild_public` and `run.purge` make the files below `public/runs/<run>/` match
what anyone may read of the run now: nothing if it is suspended or a draft, else its teasers, and
more if it is open. They run in a queue of their own, so a takedown does not wait for a build. Approving
a run asks for a rebuild too _(assumed, commons names other causes)_, as its teasers become public then.

Not done yet:

- The CDN is not purged, as none is connected. Public files may be cached for 5 minutes _(assumed)_,
  so for that long a file can still be opened after a takedown.
- A takedown whose Job fails three times, as when the store is down, leaves the public files there.
  The Job is `failed` then, and the admins of the organization, or of the platform, get a Notice. See
  `docs/sop-failed-jobs.md` in commons.
- A worker that is killed while it does a `run.rebuild_public` may have written a public file just after
  a takedown. It stays until the Job is taken up again, about 6 minutes later. After the third try, or
  if the worker was only frozen and wakes up after another one did the Job, it stays until the next
  change of access or upload.
- All runs share one queue for public files, so a takedown waits for a rebuild that is in work.
- A worker that is stopped during a build uses up one of its three tries. Once it has been silent for
  5 minutes, a `run.rebuild_public` removes the public files that it left, and the next try the private
  ones. After the last try the private ones stay, also if the store or the database was down then.
- If a run is taken down and restored while a new revision is published, some of its public links can
  be dead until the `run.rebuild_public` after it has run.
- A run whose revision has no files in the store, as in the demo seed, makes `run.rebuild_public` fail
  as soon as anything of it is public.
- The folder `build-*` of a killed worker stays in `WORKER_DIR`. Remove it before the next start.
- Links to the files of an old revision stop working after a new upload. Protected ones stop also if
  only the dates are new. Learners get the new address when they load the outline again.
- If the scanner goes away while the worker runs, a build waits 15 minutes for it in each of its three
  tries. Then it fails, and the author reads only that there was an internal error.
- When access is opened or a run is restored, its public links are there at once, but its files only
  after the Job has run. If that fails three times, they stay dead until the next change or upload.
- The audit event `run.purge` that commons asks for is not written. The one for the takedown is.
- Builds from a commit, and the accessibility check.

The ZIP needs a `manifest.json` that lists the lessons. Its name and form are _(assumed)_:

```json
{"version": 1, "was_in": 3, "items": [
  {"path": "week1/intro/", "title": "Welcome", "kind": "page", "flags": {"teaser": true}},
  {"path": "week1/sampling.pdf", "title": "Sampling", "kind": "pdf",
   "starts_at": "2027-01-11T09:00:00+05:30", "was": "week1/old-name.pdf"}
]}
```

- `version` is the version of this format.
- `path` is a file, or a folder (with `/` at the end) and all that is in it. Every file must
  belong to a lesson, as learners could not open it otherwise. A folder needs an `index.html`, which
  opens first _(assumed)_.
- `kind` is `page`, `pdf`, `slides`, `video`, `audio` or `notebook`.
- `flags` can have `teaser`, `preview` and `hidden`.
- `starts_at` and `ends_at` are optional. A `schedule.yaml` is refused for now, and dates in
  the files themselves are not read.
- `was` is for a renamed lesson: its path in revision `was_in`, which must be the current one.
  If anyone saves new dates meanwhile, the build is refused, and `was_in` needs the new number.
  The lesson then keeps its id, and learners keep their progress. Take `was` away again in the
  next upload. Only the same ZIP may be sent again with it, as long as no id has moved since.
  To do the same rename once more, such as to undo a swap, first upload the course as it is in the
  current revision, without any `was`. Then upload the renamed one, with the new number in `was_in`.
- A lesson cannot be inside of another.
- Any other member is refused, `modules` too for now, and so is one that is there twice.

Without `was`, a lesson keeps the id of its path. So an older ZIP brings back its files, but
not the ids of that time: after a swap, each lesson gets the progress of the other.

Limits _(assumed)_: 10,000 files, 5,000 folders, 2,000 MB for one file, 20 MB for a page, script or
other text, 5 GB unpacked, 256 lessons over the life of a run. Only the kinds of files in `allowed`
(`internal/bundle/bundle.go`) are let in. Links, encrypted files, and files that begin like a
common program or archive are refused. The rest is for the scanner.

The scanner is ClamAV's daemon, `clamd`, next to the worker, with `freshclam` for the
signatures. A course that could not be scanned is never published. `clamd.conf` needs more than
its defaults, or it calls large files clean without having read them:

```
StreamMaxLength 2000M
MaxFileSize 2000M
MaxScanSize 4000M
MaxScanTime 1200000
AlertExceedsMax yes
AlertEncrypted yes
MaxHTMLNormalize 100M
MaxHTMLNoTags 100M
MaxScriptNormalize 100M
PCREMaxFileSize 2000M
```

Measured on a laptop with ClamAV 1.5.5: about 1 GB of memory at rest. A file of 2,000 MB
takes 4 minutes and up to 2.8 GB of memory. clamd also needs 6 GB of free space in its temporary folder for each scan
at a time. When that is full, it may call a file clean that it could not unpack. The worker takes no
course before it has proved that the scanner works (`scan.Clamd.Check`), which can take
some minutes at each start. This finds out when one of the first six settings is missing. clamd never says when a file was too large for the last
four. To run the check alone, with a clamd that listens on TCP:

```sh
CLAMD_ADDRESS=tcp://127.0.0.1:3310 CLAMD_MAX=2097152000 go test -v -run RealClamd ./internal/scan
```

clamd has no password, so its port must not be open to others.

## Layout

| Path | Contents |
|---|---|
| `cmd/api` | Server entry point (`main.go`) |
| `cmd/migrate` | Migration tool |
| `cmd/worker`, `internal/worker` | Work that no request waits for: moving runs whose dates have come, ending enrolments whose end date has passed, and running queued Jobs (`queue.go`, needs pgdb's `20261230190000_job_queue`) |
| `internal/server` | Route wiring (the endpoint tables above come from here) |
| `internal/users`, `internal/roles` | Identity, consents, notices, erasure, user admin, roles/grants |
| `internal/catalogue` | Orgs, courses, runs reads/writes |
| `internal/runs`, `internal/content`, `internal/access` | Run lifecycle, content reads, flow-3 access decisions |
| `internal/enrolments` | Enrolments, progress, completion, certificates |
| `internal/revisions`, `internal/questionbank`, `internal/uploads`, `internal/jobs` | Revision/question-bank builds, uploads, job rows |
| `internal/bundle`, `internal/scan` | Checking and unpacking the ZIP of a course, and scanning it with ClamAV |
| `internal/publish` | The Jobs that publish a course and keep its public files right |
| `internal/platform` | Settings and audit log |
| `internal/internalapi`, `internal/service` | Internal service endpoints and credentials |
| `internal/auth`, `internal/authz`, `internal/reauth` | Token verification, `access_check()` grants, recent-sign-in checks |
| `internal/web`, `internal/db`, `internal/ist`, `internal/idempotency`, `internal/audit`, `internal/identity`, `internal/config`, `internal/settings` | Shared HTTP/problem/pagination helpers, DB, IST times, idempotency, audit, identity, config |
| `db/seed` | Demo data (`go run ./cmd/migrate seed`) |
| `postman`, `scripts` | Postman collection/QA setup, helper scripts |

## Tests

The HTTP integration tests require a migrated disposable database configured with
`TEST_DATABASE_URL`.

```sh
go vet ./...
go test -count=1 ./...
```

To test with the row-level policies of `rbac`, apply its migrations after Core's and set
`TEST_APP_DATABASE_URL` to a login that is only a member of `commons_app`. The server then uses
that login, and the fixtures use `TEST_DATABASE_URL`. `TEST_WORKER_DATABASE_URL` does the same for
the worker, with a member of `commons_worker`.

The tests that publish a course keep the files in memory. With `TEST_S3_ENDPOINT`, `TEST_S3_BUCKET`,
`TEST_S3_ACCESS_KEY` and `TEST_S3_SECRET_KEY` they use a real store, and `internal/uploads` tests its
calls there too. Use a bucket made for this, as some files stay in it.

The integration tests skip without `TEST_DATABASE_URL`, and `go test` still
reports success. Latest validation, 2026-12-23: `go build`, `go vet`, `gofmt`
and `go test -count=1 ./...` passed on PostgreSQL 18.7, on a seeded and an
unseeded database. An existing database needs `go run ./cmd/migrate up`.

A database that has the API's old stop-gap migrations (`20261220000000` to
`20261223000000`, from `db/migrations`, now removed) cannot move to pgdb's Core
migrations: `up` stops because `display_name` exists already. Make it again.

## Newman

Run `postman/qa-setup.sql` after the demo seed, start the API with `DEV_AUTH=1`
and the documented service tokens, then run
`newman run postman/commons-api.postman_collection.json`. `baseUrl` must include
`/api/v1`; `host` is the server origin for health and internal routes. Folder 12
(uploads) also needs an S3-compatible store: set `S3_ENDPOINT`, `S3_REGION`,
`S3_UPLOADS_BUCKET`, `S3_ACCESS_KEY` and `S3_SECRET_KEY`. MinIO no longer
publishes free Docker images; SeaweedFS (`chrislusf/seaweedfs`, `weed server -s3`)
works, with a bucket made by `s3.bucket.create -name uploads` in `weed shell`.

Latest run, 2027-01-02, on Core and `rbac` migrations with the demo seed,
`qa-setup.sql` and Versity S3 Gateway: 180 requests and 323 assertions, none failed.
The worker makes no question-bank versions and no certificates yet; the
collection expects 404 for their reads until it does.

## Not in this service

Job workers (revision builds, question-bank builds, repository creation and access sync,
certificate issue, erasure): this API only writes the queued `job` rows. `cmd/worker` can run
them, and does so for the kinds named above. Guardian messages for minors are not built: the email path is
not designed, and a Job kind for them is proposed in
[docs/proposals](docs/proposals/m18-guardian-notify.md). The other proposals there cover
`user.login` and the search limits.

## License

MIT — see the `LICENSE` file.
