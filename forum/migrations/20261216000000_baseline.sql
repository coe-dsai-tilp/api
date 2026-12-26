-- Forum service: time zone, roles, shared trigger functions and the helpers
-- that read the caller's context. See docs/forum/migrations.md.

-- migrate:up
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
  EXECUTE format('ALTER DATABASE %I SET timezone TO %L', current_database(), 'Asia/Kolkata');
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'forum_app') THEN
    CREATE ROLE forum_app NOLOGIN;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'forum_worker') THEN
    CREATE ROLE forum_worker NOLOGIN;
  END IF;
END $$;

GRANT USAGE ON SCHEMA public TO forum_app, forum_worker;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO forum_app, forum_worker;

CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END $$;

CREATE FUNCTION forbid_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = '23514';
END $$;

-- The caller's context. The service sets both values with
-- set_config(name, value, true) at the start of every transaction. If they are
-- unset, forum_uid() is null and forum_has() is false, so nothing matches.
CREATE FUNCTION forum_uid() RETURNS uuid LANGUAGE sql STABLE AS $$
  SELECT nullif(current_setting('forum.user_id', true), '')::uuid
$$;

-- forum.grants is a JSON array of {"permission", "scope_type", "scope_id"}, as
-- returned by the Core API for this caller. A platform grant has no scope_id.
CREATE FUNCTION forum_has(p_perm text, p_run uuid, p_course uuid, p_org uuid)
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT EXISTS (
    SELECT 1
      FROM jsonb_to_recordset(
             coalesce(nullif(current_setting('forum.grants', true), '')::jsonb, '[]'::jsonb)
           ) AS g(permission text, scope_type text, scope_id uuid)
     WHERE g.permission = p_perm
       AND (g.scope_type = 'platform'
         OR (g.scope_type = 'run'    AND g.scope_id = p_run)
         OR (g.scope_type = 'course' AND g.scope_id = p_course)
         OR (g.scope_type = 'org'    AND g.scope_id = p_org)))
$$;

-- True for the worker role and for members of it.
CREATE FUNCTION forum_is_worker() RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT pg_has_role(current_user, 'forum_worker', 'member')
$$;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP FUNCTION forum_is_worker();
DROP FUNCTION forum_has(text, uuid, uuid, uuid);
DROP FUNCTION forum_uid();
DROP FUNCTION forbid_change();
DROP FUNCTION set_updated_at();
ALTER DEFAULT PRIVILEGES IN SCHEMA public
  REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM forum_app, forum_worker;
REVOKE USAGE ON SCHEMA public FROM forum_app, forum_worker;
-- The roles are cluster-wide and may be shared, so they stay.
DO $$
BEGIN
  EXECUTE format('ALTER DATABASE %I RESET timezone', current_database());
END $$;
