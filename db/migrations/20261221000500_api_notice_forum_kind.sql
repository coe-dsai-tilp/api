-- Stop-gap: the internal Forum endpoint (POST /internal/notices) writes
-- Notices of kind 'forum', which Core's notice_kind_check does not allow
-- yet (consent, run, account, incident). Move to commons/src/migrations
-- after Core review.

-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE notice DROP CONSTRAINT notice_kind_check;
ALTER TABLE notice ADD CONSTRAINT notice_kind_check
  CHECK (kind = ANY (ARRAY['consent', 'run', 'account', 'incident', 'forum']));

-- migrate:down
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM notice WHERE kind = 'forum') THEN
    RAISE EXCEPTION 'cannot roll back while forum notices exist';
  END IF;
END $$;

ALTER TABLE notice DROP CONSTRAINT notice_kind_check;
ALTER TABLE notice ADD CONSTRAINT notice_kind_check
  CHECK (kind = ANY (ARRAY['consent', 'run', 'account', 'incident']));
