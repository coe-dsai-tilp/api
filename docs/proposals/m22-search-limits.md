# Proposal: every paging and search limit as a platform setting

For: the migrations team (`commons/src/migrations`).
From: the Core API, audit finding M22.
Date: 2026-12-23. Spec read: `commons` at efb7e51.

Status: **proposed, not approved, nothing implemented.**

The API will not implement M22 until the team has decided.

## Problem

api.md section 1 gives the numbers for paging, depth caps and unbounded
queries. Some are platform settings. Others are fixed in the text, so changing
one needs a release.

Today the API enforces the default limit, the page maximum and the cursor
lifetime. It has no depth caps, `truncated`, `limit=all` or
`query.unbounded`.

## Proposal

Make every number below a platform setting.

| Number | Key | Today in `commons` | Default | Proposed range _(assumed)_ |
|--------|-----|--------------------|---------|----------------------------|
| Page maximum | `page_size_max` | Seeded. The API reads it | 100 | 1 to 100, see question 1 |
| Default `limit` | `page_size_default` _(name assumed)_ | Missing. Fixed in API code | 20 | 1 to `page_size_max` |
| Anonymous depth cap | `anonymous_result_cap` | Seeded. Not read yet | 500 | 1 or more (as the API checks it now) |
| Signed-in depth cap | `signed_in_result_cap` | Seeded. Not read yet | 5000 | 1 or more (as the API checks it now) |
| Unbounded page maximum | `unbounded_page_size_max` _(name assumed)_ | Missing. Text only | 10000 | 100 to 10000 |
| Sign-in age for unbounded calls | `unbounded_max_age` | Seeded. Not read yet | 3600 s | 60 to 86400 (as the API checks it now) |
| Cursor lifetime | `cursor_expiry` _(name assumed)_ | Missing. Fixed in API code | `PT24H` | `PT5M` to `P7D` |

All the defaults are marked _(assumed)_ in api.md.

So three keys are new. Four already exist.

## Suggested migration

`platform_setting` has no constraint on keys or values. The only change is
three seed rows. This is a suggestion. The team names and owns it.

`YYYYMMDDHHMMSS_seed_paging_settings.sql`

```sql
-- migrate:up
SET LOCAL lock_timeout = '5s';

INSERT INTO platform_setting (key, value) VALUES
  ('page_size_default',       '20'),
  ('unbounded_page_size_max', '10000'),
  ('cursor_expiry',           '"PT24H"')
ON CONFLICT (key) DO NOTHING;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DELETE FROM platform_setting WHERE updated_by IS NULL AND key IN (
  'page_size_default', 'unbounded_page_size_max', 'cursor_expiry');
```

The SQL has not been run. `src/migrations/tests/run.sh` has not been run.

## Suggested wording

api.md section 1, Pagination:

> - `limit` defaults to the platform setting `page_size_default` (default 20
>   _(assumed)_). Its maximum is `page_size_max`.
> - Cursors are opaque, signed, and expire after `cursor_expiry` (default 24
>   hours _(assumed)_).

api.md section 1, Unbounded queries:

> - Even then, one page holds at most `unbounded_page_size_max` rows (default
>   10,000 _(assumed)_).

data-model.md, platform_setting: add the three keys to the `key` row. The
setting keys and their types in `src/API/api.json` need the same three.

## When a value changes

Cursors are signed and may be in use when an admin changes a setting.

| Setting | Effect on cursors in use _(assumed design)_ |
|---------|---------------------------------------------|
| Depth caps | The cursor carries the count of rows returned so far. Each page compares it with the current cap. A lower cap ends a running query on its next page, with `truncated: true`. A higher cap lets it go further |
| `page_size_max` | The limit is not part of the cursor. A client that keeps sending an old, larger `limit` gets `422` with the new maximum |
| `page_size_default` | Applies from the next page of a client that sends no `limit` |
| `cursor_expiry` | The expiry time is inside the cursor. Only new cursors get the new lifetime |
| `unbounded_page_size_max`, `unbounded_max_age` | Checked on each call |

## In the API, after approval

- Validators for the three new keys in `internal/platform/validate.go`. A key
  it does not list is `404`.
- Depth caps, `truncated`, then `limit=all` and `query.unbounded`.
- `GET /users/me/notices` and `GET /users/me/consents` pass the fixed ceiling
  and ignore `page_size_max`. That needs fixing with the rest.

## Open questions

1. api.md says `page_size_max` can only lower a ceiling of 100 fixed in code.
   Section 7 item 23 records this as decided. "All numbers are settings" could
   mean the ceiling too. Does the ceiling stay in code, move to a setting, or
   go away? This proposal does not decide.
2. The same applies to `unbounded_page_size_max`. Should code hold 10,000 as a
   ceiling? The range above assumes it does.
3. Should the depth caps have an upper bound?
4. Should `page_size_default` above `page_size_max` be refused, or cut to the
   maximum?
5. Are the ranges and the new key names right?

## Approval

Decision:

By, date:
