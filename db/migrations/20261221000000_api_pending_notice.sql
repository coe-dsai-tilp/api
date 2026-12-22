-- Items that commons HANDOVER.md lists as "Pending in src/", needed by the
-- internal API now. A stop-gap, like 20261220000000_api_pending_core.sql: it
-- belongs in commons src/migrations, and is deleted here once commons has the
-- same change (see README, "Pending in commons").
--
--   * notice.kind 'forum' (api.md section 3, Notice; api-internal.md, POST
--     /internal/notices).
--   * notice.ref, the forum's reference for a forum Notice, from which Core
--     makes the text, so the forum sends no personal data _(assumed)_.
--   * notice.idempotency_key, because the forum retries POST /internal/notices
--     from its outbox with an Idempotency-Key, and a service has no User row
--     for the idempotency_key table _(assumed)_.
--
-- Follows docs/conduct-migrations.md: lock_timeout per block, expand only.

-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE notice DROP CONSTRAINT notice_kind_check;
ALTER TABLE notice ADD CONSTRAINT notice_kind_check
  CHECK (kind IN ('consent', 'run', 'account', 'incident', 'forum'));

ALTER TABLE notice ADD COLUMN ref text;
ALTER TABLE notice ADD COLUMN idempotency_key uuid UNIQUE;
ALTER TABLE notice ADD CONSTRAINT notice_forum_has_ref
  CHECK ((kind = 'forum') = (ref IS NOT NULL));

-- migrate:down
SET LOCAL lock_timeout = '5s';

ALTER TABLE notice DROP CONSTRAINT notice_forum_has_ref;
ALTER TABLE notice DROP COLUMN idempotency_key;
ALTER TABLE notice DROP COLUMN ref;
DELETE FROM notice WHERE kind = 'forum';
ALTER TABLE notice DROP CONSTRAINT notice_kind_check;
ALTER TABLE notice ADD CONSTRAINT notice_kind_check
  CHECK (kind IN ('consent', 'run', 'account', 'incident'));
