-- Hardening fixes over the 6 draft forum migrations:
-- 1. Handle missing/invisible post_report target without PL/pgSQL 55000 error.
-- 2. Enforce handler-only reply.status changes in reply_before_update().
-- 3. Add retry, claim, backoff, and idempotency_key columns to outbox.
-- 4. Add durable forum_idempotency_key table for multi-replica POST retries.

-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION thread_before_insert() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  t thread_type%ROWTYPE;
  other record;
BEGIN
  SELECT * INTO t FROM thread_type WHERE type = NEW.type;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'unknown thread type %', NEW.type USING ERRCODE = '23514';
  END IF;
  IF t.run_required AND (NEW.run_id IS NULL) THEN
    RAISE EXCEPTION 'a % needs a run', NEW.type USING ERRCODE = '23514';
  END IF;
  IF NOT (NEW.status = 'open') THEN
    RAISE EXCEPTION 'a new thread is open' USING ERRCODE = '23514';
  END IF;
  IF NOT ('open' = ANY (t.statuses)) THEN
    RAISE EXCEPTION 'type % has no open status', NEW.type USING ERRCODE = '23514';
  END IF;
  IF NEW.type = 'post_report' THEN
    IF NEW.target_thread_id IS NOT NULL THEN
      SELECT run_id, type INTO other FROM thread WHERE id = NEW.target_thread_id;
    ELSE
      SELECT th.run_id, th.type INTO other
        FROM reply r JOIN thread th ON th.id = r.thread_id WHERE r.id = NEW.target_reply_id;
    END IF;
    IF NOT FOUND OR other.run_id IS NULL OR other.type <> 'discussion' OR other.run_id IS DISTINCT FROM NEW.run_id THEN
      RAISE EXCEPTION 'the reported post is not in this run' USING ERRCODE = '23514';
    END IF;
  END IF;
  NEW.ref := t.ref_prefix || '-' || to_char(now(), 'YYYY') || '-'
             || lpad(nextval('thread_ref_seq')::text, 6, '0');
  IF t.ack_hours IS NOT NULL THEN NEW.ack_due_at := now() + make_interval(hours => t.ack_hours); END IF;
  IF t.due_days  IS NOT NULL THEN NEW.due_at     := now() + make_interval(days  => t.due_days);  END IF;
  NEW.last_activity_at := now();
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION reply_before_update() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  th record;
  handler boolean;
BEGIN
  IF NEW.thread_id IS DISTINCT FROM OLD.thread_id OR NEW.author_id IS DISTINCT FROM OLD.author_id
     OR NEW.internal IS DISTINCT FROM OLD.internal OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'a reply has a fixed field' USING ERRCODE = '23514';
  END IF;
  SELECT type, audience, status, run_id, course_id, org_id INTO th FROM thread WHERE id = OLD.thread_id;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'this reply can no longer be edited' USING ERRCODE = '23514';
  END IF;
  handler := forum_is_worker()
    OR forum_is_handler(th.type, th.audience, th.run_id, th.course_id, th.org_id);
  IF NEW.status IS DISTINCT FROM OLD.status THEN
    IF NOT handler THEN
      RAISE EXCEPTION 'only a handler may change reply status' USING ERRCODE = '23514';
    END IF;
    IF OLD.status = 'removed' THEN
      RAISE EXCEPTION 'a removed reply stays removed' USING ERRCODE = '23514';
    END IF;
  END IF;
  IF NEW.body IS DISTINCT FROM OLD.body THEN
    IF NEW.author_id IS DISTINCT FROM forum_uid() OR th.type <> 'discussion'
       OR th.status <> 'open' OR OLD.status <> 'visible' THEN
      RAISE EXCEPTION 'this reply can no longer be edited' USING ERRCODE = '23514';
    END IF;
    NEW.edited_at := now();
  END IF;
  RETURN NEW;
END $$;

ALTER TABLE outbox
  ADD COLUMN IF NOT EXISTS attempts        int NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  ADD COLUMN IF NOT EXISTS next_attempt_at timestamptz NOT NULL DEFAULT now(),
  ADD COLUMN IF NOT EXISTS locked_at       timestamptz,
  ADD COLUMN IF NOT EXISTS last_error      text,
  ADD COLUMN IF NOT EXISTS idempotency_key uuid NOT NULL DEFAULT gen_random_uuid();

CREATE INDEX IF NOT EXISTS outbox_claim_idx
  ON outbox (next_attempt_at, created_at)
  WHERE sent_at IS NULL;

-- Skip expired threads still referenced as the target of a surviving
-- post_report (otherwise DELETE violates thread_target_thread_id_fkey or
-- thread_target_reply_fk and aborts the entire cleanup batch).
CREATE OR REPLACE FUNCTION forum_cleanup_expired() RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n1 int;
  n2 int;
BEGIN
  PERFORM set_config('forum.cleanup', 'on', true);
  CREATE TEMP TABLE expired ON COMMIT DROP AS
    SELECT t.id FROM thread t JOIN thread_type ty ON ty.type = t.type
     WHERE ty.retention_days IS NOT NULL AND t.closed_at IS NOT NULL
       AND t.closed_at < now() - make_interval(days => ty.retention_days);
  LOOP
    DELETE FROM expired e
     WHERE EXISTS (
       SELECT 1 FROM thread r
        WHERE r.id NOT IN (SELECT id FROM expired)
          AND (r.target_thread_id = e.id
               OR r.target_reply_id IN (SELECT rp.id FROM reply rp WHERE rp.thread_id = e.id)));
    EXIT WHEN NOT FOUND;
  END LOOP;
  INSERT INTO outbox (kind, thread_id, payload)
    SELECT 'attachment.purge', a.thread_id, jsonb_build_object('storage_key', a.storage_key)
      FROM attachment a WHERE a.thread_id IN (SELECT id FROM expired);
  -- Delete referencing reports before their target threads/replies so FK checks pass.
  DELETE FROM thread WHERE id IN (SELECT id FROM expired) AND type = 'post_report';
  GET DIAGNOSTICS n1 = ROW_COUNT;
  DELETE FROM thread WHERE id IN (SELECT id FROM expired);
  GET DIAGNOSTICS n2 = ROW_COUNT;
  DROP TABLE expired;
  DELETE FROM outbox WHERE sent_at IS NOT NULL AND sent_at < now() - interval '30 days';
  RETURN n1 + n2;
END $$;

CREATE TABLE forum_idempotency_key (
  scope_key        text PRIMARY KEY,
  user_id          uuid,
  request_sha256   text NOT NULL CHECK (request_sha256 ~ '^[0-9a-f]{64}$'),
  response_status  int,
  response_headers jsonb,
  response_body    jsonb,
  expires_at       timestamptz NOT NULL DEFAULT (now() + interval '24 hours'),
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX forum_idempotency_expires_idx ON forum_idempotency_key (expires_at);

ALTER TABLE forum_idempotency_key ENABLE ROW LEVEL SECURITY;

CREATE POLICY forum_idempotency_worker ON forum_idempotency_key
  FOR ALL TO forum_worker USING (true) WITH CHECK (true);

CREATE POLICY forum_idempotency_app ON forum_idempotency_key
  FOR ALL TO forum_app
  USING (user_id = forum_uid())
  WITH CHECK (user_id = forum_uid());

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP POLICY IF EXISTS forum_idempotency_app ON forum_idempotency_key;
DROP POLICY IF EXISTS forum_idempotency_worker ON forum_idempotency_key;
ALTER TABLE IF EXISTS forum_idempotency_key DISABLE ROW LEVEL SECURITY;
DROP TABLE IF EXISTS forum_idempotency_key;

DROP INDEX IF EXISTS outbox_claim_idx;
CREATE OR REPLACE FUNCTION forum_cleanup_expired() RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n int;
BEGIN
  PERFORM set_config('forum.cleanup', 'on', true);
  CREATE TEMP TABLE expired ON COMMIT DROP AS
    SELECT t.id FROM thread t JOIN thread_type ty ON ty.type = t.type
     WHERE ty.retention_days IS NOT NULL AND t.closed_at IS NOT NULL
       AND t.closed_at < now() - make_interval(days => ty.retention_days);
  INSERT INTO outbox (kind, thread_id, payload)
    SELECT 'attachment.purge', a.thread_id, jsonb_build_object('storage_key', a.storage_key)
      FROM attachment a WHERE a.thread_id IN (SELECT id FROM expired);
  DELETE FROM thread WHERE id IN (SELECT id FROM expired);
  GET DIAGNOSTICS n = ROW_COUNT;
  DROP TABLE expired;
  DELETE FROM outbox WHERE sent_at IS NOT NULL AND sent_at < now() - interval '30 days';
  RETURN n;
END $$;
ALTER TABLE outbox
  DROP COLUMN IF EXISTS idempotency_key,
  DROP COLUMN IF EXISTS last_error,
  DROP COLUMN IF EXISTS locked_at,
  DROP COLUMN IF EXISTS next_attempt_at,
  DROP COLUMN IF EXISTS attempts;

CREATE OR REPLACE FUNCTION reply_before_update() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  th record;
BEGIN
  IF NEW.thread_id IS DISTINCT FROM OLD.thread_id OR NEW.author_id IS DISTINCT FROM OLD.author_id
     OR NEW.internal IS DISTINCT FROM OLD.internal OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'a reply has a fixed field' USING ERRCODE = '23514';
  END IF;
  IF OLD.status = 'removed' AND NEW.status IS DISTINCT FROM OLD.status THEN
    RAISE EXCEPTION 'a removed reply stays removed' USING ERRCODE = '23514';
  END IF;
  IF NEW.body IS DISTINCT FROM OLD.body THEN
    SELECT type, status INTO th FROM thread WHERE id = OLD.thread_id;
    IF NEW.author_id IS DISTINCT FROM forum_uid() OR th.type <> 'discussion'
       OR th.status <> 'open' OR OLD.status <> 'visible' THEN
      RAISE EXCEPTION 'this reply can no longer be edited' USING ERRCODE = '23514';
    END IF;
    NEW.edited_at := now();
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION thread_before_insert() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  t thread_type%ROWTYPE;
  other record;
BEGIN
  SELECT * INTO t FROM thread_type WHERE type = NEW.type;
  IF t.run_required AND (NEW.run_id IS NULL) THEN
    RAISE EXCEPTION 'a % needs a run', NEW.type USING ERRCODE = '23514';
  END IF;
  IF NOT (NEW.status = 'open') THEN
    RAISE EXCEPTION 'a new thread is open' USING ERRCODE = '23514';
  END IF;
  IF NOT ('open' = ANY (t.statuses)) THEN
    RAISE EXCEPTION 'type % has no open status', NEW.type USING ERRCODE = '23514';
  END IF;
  IF NEW.type = 'post_report' THEN
    IF NEW.target_thread_id IS NOT NULL THEN
      SELECT run_id, type INTO other FROM thread WHERE id = NEW.target_thread_id;
    ELSE
      SELECT th.run_id, th.type INTO other
        FROM reply r JOIN thread th ON th.id = r.thread_id WHERE r.id = NEW.target_reply_id;
    END IF;
    IF other.run_id IS NULL OR other.type <> 'discussion' OR other.run_id IS DISTINCT FROM NEW.run_id THEN
      RAISE EXCEPTION 'the reported post is not in this run' USING ERRCODE = '23514';
    END IF;
  END IF;
  NEW.ref := t.ref_prefix || '-' || to_char(now(), 'YYYY') || '-'
             || lpad(nextval('thread_ref_seq')::text, 6, '0');
  IF t.ack_hours IS NOT NULL THEN NEW.ack_due_at := now() + make_interval(hours => t.ack_hours); END IF;
  IF t.due_days  IS NOT NULL THEN NEW.due_at     := now() + make_interval(days  => t.due_days);  END IF;
  NEW.last_activity_at := now();
  RETURN NEW;
END $$;
