# API Database and Endpoint Audit

Audit date: 2026-12-23

## Repository state

Commit IDs read from the checked-out branch refs:

| Repository | Branch | Latest checked-out commit |
|---|---|---|
| API | `final-api` | `c8f79caaa4dd1470b2729ffca419f09ab3b0da94` |
| Nested `pgdb` | `develop` | `8acdde4e082627debbccd556439d148bf333cfbb` |

## Work completed

### Local tools and database

- Installed Newman 6.2.3 through the existing npm dependency.
- Installed PostgreSQL 18.7. The PostgreSQL Windows service was running after installation.
- Created a local `commons_dev` database.
- Applied the API/Core migrations: 15 migrations were applied.
- Loaded `db/seed/demo.sql`.
- Ran `postman/qa-setup.sql` to create QA users and reset the QA Run.

The Postman collection makes changes to this development database (users, enrolments, Runs, settings, audit events, and other test records). Run `postman/qa-setup.sql` again before another full collection run to reset the QA Run. The database is local test data, not a production or shared database.

### Automated checks

- `go test -count=1 ./...` passed.
- The final Newman run completed 156 requests and 262 assertions:
  - 219 assertions passed.
  - 43 assertions failed.
- An earlier Newman attempt was invalid because the API process stopped after its health check and the requests received connection refusals. The 219/43 result is from the later run while the API was responding.

## Remaining Postman failures

The 43 failed assertions are attributable to incomplete or malformed Postman collection setup. They do not, by themselves, prove that the API handlers fail with valid requests.

### Upload, revision, and question-bank sequence: 19 failures

The requests in this part of the collection reference variables that are not defined or populated by the collection, including `run`, `upload`, `course`, `job`, `version`, `enrolment`, `item`, and `partFile`. In the observed run, the API received literal paths such as `/api/v1/runs/{{run}}/uploads`; the first request therefore returned 404, and later requests had no valid upload or job IDs to use.

Further prerequisites and sequence issues:

- The API had no S3-compatible upload store configured. Its logs returned “upload object storage is not configured” for upload operations.
- `partFile` was not present, so Newman reported that it could not load the binary file. The corresponding content digest and declared whole-upload checksum also need to match the fixture bytes.
- The upload request sequence deletes the upload before appending a bundle revision with that upload ID. The API requires a bundle upload to remain `complete` and unused; deleting it marks it aborted, so it cannot subsequently build a revision.
- Question-bank build, revision lookup, job lookup, and progress/certificate requests depend on IDs from earlier steps. Those failures cascade after the initial IDs are missing.

To rerun this portion properly, the collection needs setup scripts that capture response IDs, a valid small upload fixture and matching digests, an S3-compatible local store and bucket, and a corrected order or separate uploads for deletion versus revision building.

## Migration handover context

The following status and required migration work were provided by the user; they were not independently verified during this endpoint test run.

- The API currently has five temporary migration files for changes that were missing from Core.
- Those changes have been rewritten as four migrations in `pgdb`: display name, guardian email, forum notices, and additional audit actions.
- `access_check()` is not in `pgdb`. The API and RBAC currently have different versions, so the authoritative version needs to be chosen before moving it. Keep it in a separate migration file for now.
- `display_name` has a default because the first-platform-admin bootstrap script fails without one.
- Reported checks pass on PostgreSQL 16 and 18 for Core, search, and RBAC, and the API's own tests pass when `access_check()` remains separate.

When the API adopts the new migrations:

1. Remove the API's five temporary migration files.
2. Keep `access_check()` in its own migration file until the API/RBAC version is agreed.
3. Recreate any database that has already run the five temporary API migrations; do not try to layer the replacement migrations over that state.
4. Update the relevant `commons` documentation as listed in its `HANDOVER.md`.

## Next steps

1. Repair the remaining Postman request definitions and missing setup/response-variable scripts without changing or skipping expected assertions.
2. Add the upload fixture and matching checksums.
3. Start/configure a local S3-compatible store and bucket, and keep uploads needed by revision tests complete and unused until the revision request.
4. Coordinate the API migration switch using the handover steps above.
5. Rerun the collection after resetting the QA Run. Report the new assertion totals and any remaining failures.
