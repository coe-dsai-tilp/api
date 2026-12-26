-- Row-level security. The rules live in functions, so that the policies stay
-- short and the same rule is used for reading, writing and testing.
--
-- The application role (forum_app) is subject to the policies. The worker role
-- (forum_worker) sees every row. The tables are owned by the migration runner,
-- which is neither of them. The tables do not use FORCE ROW LEVEL SECURITY,
-- because the trigger functions that run as the owner must write history and
-- outbox rows for callers who may not write those tables.

-- migrate:up
SET LOCAL lock_timeout = '5s';

-- Who handles a thread of this type in this scope. For an internal note, a
-- handler is anyone who may read it.
CREATE FUNCTION forum_is_handler(p_type text, p_audience text, p_run uuid, p_course uuid, p_org uuid)
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT coalesce(CASE p_type
    WHEN 'discussion'     THEN forum_has('post.moderate', p_run, p_course, p_org)
    WHEN 'post_report'    THEN forum_has('report.handle', p_run, p_course, p_org)
    WHEN 'content_report' THEN forum_has('run.write', p_run, p_course, p_org)
    WHEN 'grievance'      THEN forum_has('grievance.handle', p_run, p_course, p_org)
    WHEN 'staff_note'     THEN forum_has('note.read', p_run, p_course, p_org)
      AND CASE p_audience
            WHEN 'authors'    THEN true
            WHEN 'moderators' THEN forum_has('run.approve', p_run, p_course, p_org)
            WHEN 'admins'     THEN forum_has('user.suspend', p_run, p_course, p_org)
            ELSE false END
    ELSE false END, false)
$$;

CREATE FUNCTION forum_thread_visible(
  p_type text, p_audience text, p_status text, p_author uuid, p_participants uuid[],
  p_run uuid, p_course uuid, p_org uuid)
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT forum_uid() IS NOT NULL AND CASE
    WHEN p_type = 'staff_note' THEN forum_is_handler(p_type, p_audience, p_run, p_course, p_org)
    WHEN forum_is_handler(p_type, p_audience, p_run, p_course, p_org) THEN true
    WHEN p_author = forum_uid() OR forum_uid() = ANY (p_participants) THEN true
    WHEN p_type = 'discussion' THEN
      p_status IN ('open', 'locked') AND forum_has('post.read', p_run, p_course, p_org)
    ELSE false END
$$;

CREATE FUNCTION forum_can_create(p_type text, p_audience text, p_run uuid, p_course uuid, p_org uuid)
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT forum_uid() IS NOT NULL AND coalesce(CASE p_type
    WHEN 'discussion'     THEN forum_has('post.create', p_run, p_course, p_org)
    WHEN 'post_report'    THEN forum_has('post.read', p_run, p_course, p_org)
    WHEN 'content_report' THEN forum_has('content.read', p_run, p_course, p_org)
    WHEN 'grievance'      THEN true
    WHEN 'staff_note'     THEN forum_has('note.write', p_run, p_course, p_org)
      AND forum_is_handler(p_type, p_audience, p_run, p_course, p_org)
    ELSE false END, false)
$$;

-- A reply needs a visible thread that is still open for replies.
CREATE FUNCTION forum_can_reply(
  p_type text, p_audience text, p_status text, p_run uuid, p_course uuid, p_org uuid)
RETURNS boolean LANGUAGE sql STABLE AS $$
  SELECT forum_uid() IS NOT NULL AND p_status IN ('open', 'in_progress') AND coalesce(CASE p_type
    WHEN 'discussion' THEN forum_has('post.create', p_run, p_course, p_org)
                        OR forum_has('post.moderate', p_run, p_course, p_org)
    WHEN 'staff_note' THEN forum_has('note.write', p_run, p_course, p_org)
                       AND forum_is_handler(p_type, p_audience, p_run, p_course, p_org)
    ELSE true END, false)
$$;

ALTER TABLE thread       ENABLE ROW LEVEL SECURITY;
ALTER TABLE reply        ENABLE ROW LEVEL SECURITY;
ALTER TABLE attachment   ENABLE ROW LEVEL SECURITY;
ALTER TABLE thread_event ENABLE ROW LEVEL SECURITY;
ALTER TABLE outbox       ENABLE ROW LEVEL SECURITY;
ALTER TABLE forum_user   ENABLE ROW LEVEL SECURITY;

-- The worker sees and writes every row.
CREATE POLICY thread_worker       ON thread       FOR ALL TO forum_worker USING (true) WITH CHECK (true);
CREATE POLICY reply_worker        ON reply        FOR ALL TO forum_worker USING (true) WITH CHECK (true);
CREATE POLICY attachment_worker   ON attachment   FOR ALL TO forum_worker USING (true) WITH CHECK (true);
CREATE POLICY thread_event_worker ON thread_event FOR ALL TO forum_worker USING (true) WITH CHECK (true);
CREATE POLICY outbox_worker       ON outbox       FOR ALL TO forum_worker USING (true) WITH CHECK (true);
CREATE POLICY forum_user_worker   ON forum_user   FOR ALL TO forum_worker USING (true) WITH CHECK (true);

-- thread
CREATE POLICY thread_select ON thread FOR SELECT TO forum_app
  USING (forum_thread_visible(type, audience, status, author_id, participants, run_id, course_id, org_id));
CREATE POLICY thread_insert ON thread FOR INSERT TO forum_app
  WITH CHECK (author_id = forum_uid() AND forum_can_create(type, audience, run_id, course_id, org_id));
CREATE POLICY thread_update ON thread FOR UPDATE TO forum_app
  USING (forum_thread_visible(type, audience, status, author_id, participants, run_id, course_id, org_id)
         AND (author_id = forum_uid() OR forum_is_handler(type, audience, run_id, course_id, org_id)))
  WITH CHECK (forum_thread_visible(type, audience, status, author_id, participants, run_id, course_id, org_id));

-- reply. The subselect on thread is itself filtered by the thread policy, so a
-- reply is never visible when its thread is not.
CREATE POLICY reply_select ON reply FOR SELECT TO forum_app
  USING (EXISTS (
    SELECT 1 FROM thread t WHERE t.id = reply.thread_id AND (
      forum_is_handler(t.type, t.audience, t.run_id, t.course_id, t.org_id)
      OR (NOT reply.internal AND (reply.status = 'visible' OR reply.author_id = forum_uid())))));
CREATE POLICY reply_insert ON reply FOR INSERT TO forum_app
  WITH CHECK (author_id = forum_uid() AND EXISTS (
    SELECT 1 FROM thread t WHERE t.id = reply.thread_id
      AND forum_can_reply(t.type, t.audience, t.status, t.run_id, t.course_id, t.org_id)
      AND (NOT reply.internal OR forum_is_handler(t.type, t.audience, t.run_id, t.course_id, t.org_id))));
CREATE POLICY reply_update ON reply FOR UPDATE TO forum_app
  USING (EXISTS (
    SELECT 1 FROM thread t WHERE t.id = reply.thread_id AND (
      forum_is_handler(t.type, t.audience, t.run_id, t.course_id, t.org_id)
      OR (reply.author_id = forum_uid() AND NOT reply.internal))))
  WITH CHECK (EXISTS (SELECT 1 FROM thread t WHERE t.id = reply.thread_id));

-- attachment. A reply's attachment follows the reply, so an internal reply's
-- files stay internal.
CREATE POLICY attachment_select ON attachment FOR SELECT TO forum_app
  USING (CASE WHEN reply_id IS NULL
         THEN EXISTS (SELECT 1 FROM thread t WHERE t.id = attachment.thread_id)
         ELSE EXISTS (SELECT 1 FROM reply r WHERE r.id = attachment.reply_id) END);
CREATE POLICY attachment_insert ON attachment FOR INSERT TO forum_app
  WITH CHECK (uploaded_by = forum_uid() AND scan_status = 'pending' AND (
    CASE WHEN reply_id IS NULL
         THEN EXISTS (SELECT 1 FROM thread t WHERE t.id = attachment.thread_id AND t.author_id = forum_uid())
         ELSE EXISTS (SELECT 1 FROM reply r WHERE r.id = attachment.reply_id AND r.author_id = forum_uid()
                        AND r.thread_id = attachment.thread_id) END));

-- thread_event: handlers read the history. Nobody writes it but the trigger.
CREATE POLICY thread_event_select ON thread_event FOR SELECT TO forum_app
  USING (EXISTS (
    SELECT 1 FROM thread t WHERE t.id = thread_event.thread_id
      AND forum_is_handler(t.type, t.audience, t.run_id, t.course_id, t.org_id)));

-- outbox: the application writes nothing (the triggers do). It reads nothing.

-- forum_user: a signed-in caller reads names, and writes only their own row.
CREATE POLICY forum_user_select ON forum_user FOR SELECT TO forum_app
  USING (forum_uid() IS NOT NULL);
CREATE POLICY forum_user_insert ON forum_user FOR INSERT TO forum_app
  WITH CHECK (user_id = forum_uid());
CREATE POLICY forum_user_update ON forum_user FOR UPDATE TO forum_app
  USING (user_id = forum_uid() AND erased_at IS NULL)
  WITH CHECK (user_id = forum_uid() AND erased_at IS NULL);

-- migrate:down
SET LOCAL lock_timeout = '5s';

DROP POLICY forum_user_update ON forum_user;
DROP POLICY forum_user_insert ON forum_user;
DROP POLICY forum_user_select ON forum_user;
DROP POLICY thread_event_select ON thread_event;
DROP POLICY attachment_insert ON attachment;
DROP POLICY attachment_select ON attachment;
DROP POLICY reply_update ON reply;
DROP POLICY reply_insert ON reply;
DROP POLICY reply_select ON reply;
DROP POLICY thread_update ON thread;
DROP POLICY thread_insert ON thread;
DROP POLICY thread_select ON thread;
DROP POLICY forum_user_worker ON forum_user;
DROP POLICY outbox_worker ON outbox;
DROP POLICY thread_event_worker ON thread_event;
DROP POLICY attachment_worker ON attachment;
DROP POLICY reply_worker ON reply;
DROP POLICY thread_worker ON thread;
ALTER TABLE forum_user   DISABLE ROW LEVEL SECURITY;
ALTER TABLE outbox       DISABLE ROW LEVEL SECURITY;
ALTER TABLE thread_event DISABLE ROW LEVEL SECURITY;
ALTER TABLE attachment   DISABLE ROW LEVEL SECURITY;
ALTER TABLE reply        DISABLE ROW LEVEL SECURITY;
ALTER TABLE thread       DISABLE ROW LEVEL SECURITY;
DROP FUNCTION forum_can_reply(text, text, text, uuid, uuid, uuid);
DROP FUNCTION forum_can_create(text, text, uuid, uuid, uuid);
DROP FUNCTION forum_thread_visible(text, text, text, uuid, uuid[], uuid, uuid, uuid);
DROP FUNCTION forum_is_handler(text, text, uuid, uuid, uuid);
