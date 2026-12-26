-- Retention, cleanup and erasure. Both functions are for the worker only.

-- migrate:up
SET LOCAL lock_timeout = '5s';

-- Deletes closed threads that are past their type's retention, and old sent
-- outbox rows. The file of every deleted attachment is queued for removal
-- first. Returns the number of threads deleted. The hourly task runs it.
CREATE FUNCTION forum_cleanup_expired() RETURNS int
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

-- Called when Core reports an erasure. The display name goes. Posts stay and
-- show the placeholder name _(assumed, data model: forum posts by an erased
-- user are anonymised, not deleted)_. Reports and grievances stay until their
-- retention ends, because the platform may need them as a record.
CREATE FUNCTION forum_anonymise_user(p_user uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO forum_user (user_id, display_name, erased_at)
    VALUES (p_user, 'Deleted user', now())
  ON CONFLICT (user_id) DO UPDATE SET display_name = 'Deleted user', erased_at = now();
END $$;

REVOKE EXECUTE ON FUNCTION forum_cleanup_expired() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION forum_anonymise_user(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION forum_cleanup_expired() TO forum_worker;
GRANT EXECUTE ON FUNCTION forum_anonymise_user(uuid) TO forum_worker;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP FUNCTION forum_anonymise_user(uuid);
DROP FUNCTION forum_cleanup_expired();
