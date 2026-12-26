-- Threads, replies, attachments, history and the outbox.

-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE SEQUENCE thread_ref_seq;
GRANT USAGE ON SEQUENCE thread_ref_seq TO forum_app, forum_worker;

-- run_id, course_id, org_id, author_id and the other Core ids have no foreign
-- key: they point into another service's database. Core copies the three scope
-- ids when it checks the caller, and the forum stores them with the thread.
CREATE TABLE thread (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  ref              text NOT NULL UNIQUE,
  type             text NOT NULL REFERENCES thread_type (type),
  run_id           uuid,
  course_id        uuid,
  org_id           uuid,
  subject_type     text CHECK (subject_type IN ('run', 'item', 'course', 'user', 'enrolment')),
  subject_ref      text CHECK (char_length(subject_ref) BETWEEN 1 AND 100),
  target_thread_id uuid REFERENCES thread (id),
  target_reply_id  uuid,
  audience         text CHECK (audience IN ('authors', 'moderators', 'admins')),
  author_id        uuid NOT NULL,
  participants     uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(participants) <= 10),
  title            text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
  body             text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 10000),
  status           text NOT NULL DEFAULT 'open' CHECK (status IN (
    'open', 'in_progress', 'resolved', 'dismissed', 'withdrawn',
    'locked', 'hidden', 'removed', 'closed')),
  assignee_id      uuid,
  ack_due_at       timestamptz,
  due_at           timestamptz,
  acknowledged_at  timestamptz,
  resolution       text CHECK (char_length(resolution) BETWEEN 1 AND 10000),
  resolved_by      uuid,
  resolved_at      timestamptz,
  closed_at        timestamptz,
  edited_at        timestamptz,
  last_activity_at timestamptz NOT NULL DEFAULT now(),
  search           tsvector GENERATED ALWAYS AS (to_tsvector('simple', title || ' ' || body)) STORED,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT thread_subject CHECK ((subject_type IS NULL) = (subject_ref IS NULL)),
  CONSTRAINT thread_audience CHECK ((type = 'staff_note') = (audience IS NOT NULL)),
  CONSTRAINT thread_target CHECK (
    (type = 'post_report' AND num_nonnulls(target_thread_id, target_reply_id) = 1)
    OR (type <> 'post_report' AND num_nonnulls(target_thread_id, target_reply_id) = 0)),
  CONSTRAINT thread_scope CHECK (run_id IS NULL OR (course_id IS NOT NULL AND org_id IS NOT NULL)),
  CONSTRAINT thread_resolution CHECK (
    status NOT IN ('resolved', 'dismissed') OR resolution IS NOT NULL),
  CONSTRAINT thread_closed CHECK (
    (status IN ('resolved', 'dismissed', 'withdrawn', 'removed', 'closed')) = (closed_at IS NOT NULL))
);

CREATE TABLE reply (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  thread_id  uuid NOT NULL REFERENCES thread (id) ON DELETE CASCADE,
  author_id  uuid NOT NULL,
  -- An internal reply is seen by handlers only, never by the complainant.
  internal   boolean NOT NULL DEFAULT false,
  status     text NOT NULL DEFAULT 'visible' CHECK (status IN ('visible', 'hidden', 'removed')),
  body       text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 10000),
  edited_at  timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE thread ADD CONSTRAINT thread_target_reply_fk
  FOREIGN KEY (target_reply_id) REFERENCES reply (id);

CREATE TABLE attachment (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  thread_id    uuid NOT NULL REFERENCES thread (id) ON DELETE CASCADE,
  reply_id     uuid REFERENCES reply (id) ON DELETE CASCADE,
  uploaded_by  uuid NOT NULL,
  name         text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 255),
  content_type text NOT NULL,
  size_bytes   bigint NOT NULL CHECK (size_bytes > 0),
  storage_key  text NOT NULL UNIQUE,
  sha256       text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  scan_status  text NOT NULL DEFAULT 'pending' CHECK (scan_status IN ('pending', 'clean', 'blocked')),
  created_at   timestamptz NOT NULL DEFAULT now()
);

-- History of a thread. Written by triggers only. Never changed.
CREATE TABLE thread_event (
  id        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  thread_id uuid NOT NULL REFERENCES thread (id) ON DELETE CASCADE,
  actor_id  uuid,
  action    text NOT NULL CHECK (action IN ('create', 'status', 'assign', 'participants')),
  detail    jsonb NOT NULL DEFAULT '{}',
  at        timestamptz NOT NULL DEFAULT now()
);

-- Messages for the Core API (Notices) and for the file store. The worker sends
-- them. The application can only add rows.
CREATE TABLE outbox (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  kind       text NOT NULL CHECK (kind IN (
    'thread.created', 'thread.status', 'thread.reply', 'thread.assigned', 'attachment.purge')),
  thread_id  uuid,
  payload    jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now(),
  sent_at    timestamptz
);

CREATE INDEX thread_type_activity_idx ON thread (type, status, last_activity_at DESC);
CREATE INDEX thread_run_idx           ON thread (run_id, type, last_activity_at DESC) WHERE run_id IS NOT NULL;
CREATE INDEX thread_org_idx           ON thread (org_id, type, last_activity_at DESC) WHERE org_id IS NOT NULL;
CREATE INDEX thread_author_idx        ON thread (author_id, created_at DESC);
CREATE INDEX thread_assignee_idx      ON thread (assignee_id) WHERE assignee_id IS NOT NULL;
CREATE INDEX thread_due_idx           ON thread (due_at) WHERE closed_at IS NULL AND due_at IS NOT NULL;
CREATE INDEX thread_participants_idx  ON thread USING gin (participants);
CREATE INDEX thread_target_thread_idx ON thread (target_thread_id) WHERE target_thread_id IS NOT NULL;
CREATE INDEX thread_target_reply_idx  ON thread (target_reply_id) WHERE target_reply_id IS NOT NULL;
CREATE INDEX thread_closed_idx        ON thread (type, closed_at) WHERE closed_at IS NOT NULL;
CREATE INDEX thread_search_idx        ON thread USING gin (search);
CREATE INDEX reply_thread_idx         ON reply (thread_id, created_at);
CREATE INDEX reply_author_idx         ON reply (author_id);
CREATE INDEX attachment_thread_idx    ON attachment (thread_id);
CREATE INDEX attachment_reply_idx     ON attachment (reply_id) WHERE reply_id IS NOT NULL;
CREATE INDEX thread_event_thread_idx  ON thread_event (thread_id, at);
CREATE INDEX outbox_pending_idx       ON outbox (created_at) WHERE sent_at IS NULL;

-- Nobody deletes through a table grant. Deleting is done by
-- forum_cleanup_expired(), which runs as the owner.
REVOKE DELETE ON thread, reply, attachment, outbox, thread_event FROM forum_app, forum_worker;
REVOKE INSERT, UPDATE ON thread_event FROM forum_app, forum_worker;
REVOKE SELECT, UPDATE ON outbox FROM forum_app;
REVOKE UPDATE ON attachment FROM forum_app, forum_worker;
GRANT UPDATE (scan_status) ON attachment TO forum_worker;

CREATE TRIGGER thread_updated_at BEFORE UPDATE ON thread
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();
CREATE TRIGGER reply_updated_at BEFORE UPDATE ON reply
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();
CREATE TRIGGER thread_event_no_change BEFORE UPDATE OR DELETE ON thread_event
  FOR EACH ROW WHEN (current_setting('forum.cleanup', true) IS DISTINCT FROM 'on')
  EXECUTE FUNCTION forbid_change();

-- On insert: the reference, the deadlines, and the per-type rules.
CREATE FUNCTION thread_before_insert() RETURNS trigger LANGUAGE plpgsql AS $$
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
  -- The reported post must be visible to the reporter (the select below runs
  -- under row-level security) and must be in the same run.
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

CREATE TRIGGER thread_before_insert BEFORE INSERT ON thread
  FOR EACH ROW EXECUTE FUNCTION thread_before_insert();

-- On update: what may never change, which statuses a type allows, and who may
-- do what. A handler is defined in the row-level security migration.
CREATE FUNCTION thread_before_update() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  t thread_type%ROWTYPE;
  handler boolean;
  terminal text[] := ARRAY['resolved', 'dismissed', 'withdrawn', 'removed', 'closed'];
BEGIN
  IF NEW.ref IS DISTINCT FROM OLD.ref OR NEW.type IS DISTINCT FROM OLD.type
     OR NEW.run_id IS DISTINCT FROM OLD.run_id OR NEW.course_id IS DISTINCT FROM OLD.course_id
     OR NEW.org_id IS DISTINCT FROM OLD.org_id OR NEW.author_id IS DISTINCT FROM OLD.author_id
     OR NEW.audience IS DISTINCT FROM OLD.audience
     OR NEW.subject_type IS DISTINCT FROM OLD.subject_type OR NEW.subject_ref IS DISTINCT FROM OLD.subject_ref
     OR NEW.target_thread_id IS DISTINCT FROM OLD.target_thread_id
     OR NEW.target_reply_id IS DISTINCT FROM OLD.target_reply_id
     OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'thread % has a fixed field', OLD.ref USING ERRCODE = '23514';
  END IF;

  SELECT * INTO t FROM thread_type WHERE type = OLD.type;
  handler := forum_is_worker()
    OR forum_is_handler(OLD.type, OLD.audience, OLD.run_id, OLD.course_id, OLD.org_id);

  IF NEW.status IS DISTINCT FROM OLD.status THEN
    IF NOT (NEW.status = ANY (t.statuses)) THEN
      RAISE EXCEPTION 'type % has no status %', OLD.type, NEW.status USING ERRCODE = '23514';
    END IF;
    IF OLD.status = 'removed' THEN
      RAISE EXCEPTION 'a removed thread stays removed' USING ERRCODE = '23514';
    END IF;
    IF NEW.status = ANY (terminal) THEN
      NEW.closed_at := now();
      IF NEW.status IN ('resolved', 'dismissed') THEN
        NEW.resolved_at := now();
        NEW.resolved_by := forum_uid();
      END IF;
    ELSE
      NEW.closed_at := NULL;
    END IF;
    IF OLD.status = 'open' AND NEW.status <> 'open' AND NEW.acknowledged_at IS NULL AND handler THEN
      NEW.acknowledged_at := now();
    END IF;
  END IF;

  IF NOT handler THEN
    -- The author of a thread may withdraw a report or a grievance, and may
    -- edit an open discussion. Nothing else.
    IF NEW.status IS DISTINCT FROM OLD.status
       AND NOT (NEW.status = 'withdrawn' AND OLD.type NOT IN ('discussion', 'staff_note')
                AND OLD.status IN ('open', 'in_progress')) THEN
      RAISE EXCEPTION 'only a handler may change the status' USING ERRCODE = '23514';
    END IF;
    IF NEW.assignee_id IS DISTINCT FROM OLD.assignee_id OR NEW.participants IS DISTINCT FROM OLD.participants
       OR NEW.resolution IS DISTINCT FROM OLD.resolution OR NEW.due_at IS DISTINCT FROM OLD.due_at
       OR NEW.ack_due_at IS DISTINCT FROM OLD.ack_due_at THEN
      RAISE EXCEPTION 'only a handler may change this' USING ERRCODE = '23514';
    END IF;
  END IF;

  -- Only the author edits the text, and only of an open discussion. A report,
  -- a grievance and a note are records.
  IF NEW.title IS DISTINCT FROM OLD.title OR NEW.body IS DISTINCT FROM OLD.body THEN
    IF NOT (OLD.type = 'discussion' AND OLD.status = 'open' AND OLD.author_id = forum_uid()) THEN
      RAISE EXCEPTION 'this thread can no longer be edited' USING ERRCODE = '23514';
    END IF;
    NEW.edited_at := now();
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER thread_before_update BEFORE UPDATE ON thread
  FOR EACH ROW EXECUTE FUNCTION thread_before_update();

-- History and outbox rows. They run as the table owner, so that a learner who
-- replies, or a worker, can write them although neither may write the tables.
CREATE FUNCTION thread_after_write() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    INSERT INTO thread_event (thread_id, actor_id, action, detail)
      VALUES (NEW.id, forum_uid(), 'create', jsonb_build_object('type', NEW.type));
    INSERT INTO outbox (kind, thread_id, payload)
      VALUES ('thread.created', NEW.id, jsonb_build_object('ref', NEW.ref, 'type', NEW.type));
    RETURN NEW;
  END IF;
  IF NEW.status IS DISTINCT FROM OLD.status THEN
    INSERT INTO thread_event (thread_id, actor_id, action, detail)
      VALUES (NEW.id, forum_uid(), 'status', jsonb_build_object('from', OLD.status, 'to', NEW.status));
    INSERT INTO outbox (kind, thread_id, payload)
      VALUES ('thread.status', NEW.id, jsonb_build_object('ref', NEW.ref, 'from', OLD.status, 'to', NEW.status));
  END IF;
  IF NEW.assignee_id IS DISTINCT FROM OLD.assignee_id THEN
    INSERT INTO thread_event (thread_id, actor_id, action, detail)
      VALUES (NEW.id, forum_uid(), 'assign', jsonb_build_object('from', OLD.assignee_id, 'to', NEW.assignee_id));
    INSERT INTO outbox (kind, thread_id, payload)
      VALUES ('thread.assigned', NEW.id, jsonb_build_object('ref', NEW.ref, 'to', NEW.assignee_id));
  END IF;
  IF NEW.participants IS DISTINCT FROM OLD.participants THEN
    INSERT INTO thread_event (thread_id, actor_id, action, detail)
      VALUES (NEW.id, forum_uid(), 'participants', jsonb_build_object('to', NEW.participants));
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER thread_after_write AFTER INSERT OR UPDATE ON thread
  FOR EACH ROW EXECUTE FUNCTION thread_after_write();

-- A reply moves the thread up the list and tells the thread's people.
CREATE FUNCTION reply_after_insert() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE thread SET last_activity_at = now() WHERE id = NEW.thread_id;
  IF NOT NEW.internal THEN
    INSERT INTO outbox (kind, thread_id, payload)
      VALUES ('thread.reply', NEW.thread_id, jsonb_build_object('reply_id', NEW.id, 'by', NEW.author_id));
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER reply_after_insert AFTER INSERT ON reply
  FOR EACH ROW EXECUTE FUNCTION reply_after_insert();

-- Only the author edits the text of a reply, and only a visible one in an open
-- discussion. A handler may hide or remove a reply.
CREATE FUNCTION reply_before_update() RETURNS trigger LANGUAGE plpgsql AS $$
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

CREATE TRIGGER reply_before_update BEFORE UPDATE ON reply
  FOR EACH ROW EXECUTE FUNCTION reply_before_update();

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP TABLE outbox;
DROP TABLE thread_event;
DROP TABLE attachment;
ALTER TABLE thread DROP CONSTRAINT thread_target_reply_fk;
DROP TABLE reply;
DROP TABLE thread;
DROP FUNCTION reply_before_update();
DROP FUNCTION reply_after_insert();
DROP FUNCTION thread_after_write();
DROP FUNCTION thread_before_update();
DROP FUNCTION thread_before_insert();
DROP SEQUENCE thread_ref_seq;
