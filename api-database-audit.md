# API Database and Endpoint Audit

## Repository commits

- API repository, branch `final-api`: `c8f79caaa4dd1470b2729ffca419f09ab3b0da94`
- Nested `pgdb` repository, branch `develop`: `8acdde4e082627debbccd556439d148bf333cfbb`

## Completed

- Installed Newman 6.2.3 and PostgreSQL 18.
- Created local `commons_dev`, applied 15 migrations, loaded the demo seed, and ran `postman/qa-setup.sql`.
- Ran `go test -count=1 ./...`; it passed.
- Ran the Postman collection: 156 requests and 262 assertions. 219 passed and 43 failed.
- Removed all 10 `.md` files under `pgdb`, as requested.

## Remaining

The Postman collection needs repair and a complete local upload setup before the 43 failed assertions can be rerun successfully. The assertions were not changed or skipped.

- **Upload and revision flow:** the collection references unset variables such as `run`, `upload`, `course`, and `partFile`. The local API was not configured with an S3-compatible store, and the fixture file is missing. Later revision and question-bank requests depend on IDs from those earlier steps, so their failures cascade.
- **Member C requests:** their Postman URL path definitions duplicate `/api/v1`, so they request paths such as `/api/v1/api/v1/users/...` and receive 404 responses.

These are collection and test-environment issues; this run does not establish that the underlying API endpoints fail when called with valid inputs.
