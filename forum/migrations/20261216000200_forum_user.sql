-- The forum's copy of what it needs to show about a User. Names come from the
-- Core API (POST /users/lookup, display_name). Legal names are never stored.

-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE TABLE forum_user (
  user_id      uuid PRIMARY KEY,
  display_name text NOT NULL CHECK (char_length(display_name) BETWEEN 1 AND 64),
  erased_at    timestamptz,
  synced_at    timestamptz NOT NULL DEFAULT now(),
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TRIGGER forum_user_updated_at BEFORE UPDATE ON forum_user
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();
REVOKE DELETE ON forum_user FROM forum_app;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP TABLE forum_user;
