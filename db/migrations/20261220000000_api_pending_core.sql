-- Items that commons HANDOVER.md lists as "Pending in src/", needed by the API
-- now. This file is a stop-gap: it belongs in commons src/migrations, and is
-- deleted here once commons has the same change (see README, "Pending in
-- commons").
--
--   * app_user.display_name (data-model.md, User, note 5).
--   * app_user.guardian_email (data-model.md, User; api.md flow 1, step 6).
--   * access_check(user, permission, scope_chain), the stored permission
--     check (services-split.md section 1; api.md section 2).
--
-- Follows docs/conduct-migrations.md: lock_timeout per block, expand only.

-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE app_user ADD COLUMN display_name text;
-- Backfill rows made before the column existed. Erasure uses 'erased user'.
UPDATE app_user
   SET display_name = CASE WHEN status = 'erased' THEN 'erased user' ELSE 'Curious Koel' END
 WHERE display_name IS NULL;
ALTER TABLE app_user ALTER COLUMN display_name SET NOT NULL;
-- 1 to 64 characters, at least one letter in any script (data model, note 5).
ALTER TABLE app_user ADD CONSTRAINT app_user_display_name_valid CHECK (
  char_length(display_name) BETWEEN 1 AND 64 AND display_name ~ '[[:alpha:]]'
);

ALTER TABLE app_user ADD COLUMN guardian_email text;
ALTER TABLE app_user ADD CONSTRAINT app_user_erased_no_guardian
  CHECK (status <> 'erased' OR guardian_email IS NULL);

-- Does the User hold the permission through a grant, valid now, at any scope
-- of the chain? The chain lists the resource's scopes from the most specific
-- to the platform, as parallel arrays; the platform scope has a null id.
-- Code checks permissions, never role names (api.md section 2).
CREATE FUNCTION access_check(p_user uuid, p_permission text, p_scope_types text[], p_scope_ids uuid[])
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT EXISTS (
    SELECT 1
      FROM role_grant g
      JOIN role r ON r.id = g.role_id
      JOIN unnest(p_scope_types, p_scope_ids) AS s(scope_type, scope_id)
        ON g.scope_type = s.scope_type AND g.scope_id IS NOT DISTINCT FROM s.scope_id
     WHERE g.user_id = p_user
       AND g.valid_from <= now()
       AND (g.valid_to IS NULL OR now() < g.valid_to)
       AND r.permissions ? p_permission
  )
$$;
GRANT EXECUTE ON FUNCTION access_check(uuid, text, text[], uuid[]) TO commons_app;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP FUNCTION access_check(uuid, text, text[], uuid[]);
ALTER TABLE app_user DROP CONSTRAINT app_user_erased_no_guardian;
ALTER TABLE app_user DROP COLUMN guardian_email;
ALTER TABLE app_user DROP CONSTRAINT app_user_display_name_valid;
ALTER TABLE app_user DROP COLUMN display_name;
