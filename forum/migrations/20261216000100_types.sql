-- Thread types and the rules that differ per type. Reference data.

-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE TABLE thread_type (
  type           text PRIMARY KEY CHECK (type ~ '^[a-z][a-z_]*$'),
  title          text NOT NULL,
  ref_prefix     text NOT NULL UNIQUE CHECK (ref_prefix ~ '^[A-Z]{2,5}$'),
  run_required   boolean NOT NULL,
  -- Visibility is private unless a type says run_members.
  visibility     text NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'run_members')),
  statuses       text[] NOT NULL CHECK (statuses <> '{}'),
  ack_hours      int CHECK (ack_hours > 0),
  due_days       int CHECK (due_days > 0),
  -- Days after closing that a thread is deleted. Null keeps it.
  retention_days int CHECK (retention_days > 0)
);

REVOKE INSERT, UPDATE, DELETE ON thread_type FROM forum_app;
REVOKE DELETE ON thread_type FROM forum_worker;

-- Deadlines and retention are left null where no rule is confirmed. The
-- grievance figures are the IT Rules 2021 periods (24 hours to acknowledge, 15
-- days to dispose) _(assumed; legal to confirm)_.
INSERT INTO thread_type (type, title, ref_prefix, run_required, visibility, statuses, ack_hours, due_days) VALUES
  ('discussion',     'Discussion',             'DIS', true,  'run_members',
     '{open,locked,hidden,removed}', NULL, NULL),
  ('post_report',    'Report on a post',       'RPT', true,  'private',
     '{open,in_progress,resolved,dismissed,withdrawn}', NULL, NULL),
  ('content_report', 'Content problem report', 'CPR', true,  'private',
     '{open,in_progress,resolved,dismissed,withdrawn}', NULL, NULL),
  ('grievance',      'Grievance',              'GRV', false, 'private',
     '{open,in_progress,resolved,dismissed,withdrawn}', 24, 15),
  ('staff_note',     'Internal note',          'NOT', false, 'private',
     '{open,closed}', NULL, NULL);

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP TABLE thread_type;
