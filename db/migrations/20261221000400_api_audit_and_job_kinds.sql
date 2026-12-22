-- Stop-gap aligning the API's audit writes and Job kinds with the Core
-- schema in database/pgdb/src/schema.sql: the API writes audit actions
-- revision.build, qb.build, enrolment.complete and notice.create, object
-- types job and notice, and the Job kind notice.fanout, none of which the
-- Core CHECK lists (audit_event_action_check, audit_event_object_type_check,
-- job_kind_check) allow yet. Move this migration to commons after review
-- there. The lists below are the Core lists plus those additions.

-- migrate:up
SET LOCAL lock_timeout = '5s';

ALTER TABLE audit_event DROP CONSTRAINT audit_event_action_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_action_check CHECK (action = ANY (ARRAY[
  'user.create', 'user.login', 'user.onboard', 'user.update', 'user.identity_lock',
  'user.identity_correct', 'user.suspend', 'user.unsuspend', 'user.read',
  'user.erasure_request', 'user.erasure_cancel', 'user.erase', 'query.unbounded',
  'consent.grant', 'consent.withdraw', 'role.grant', 'role.revoke', 'role.create',
  'role.update', 'org.update', 'course.create', 'course.update', 'run.create',
  'run.update', 'run.submit', 'run.approve', 'run.reject', 'run.archive',
  'run.suspend', 'run.restore', 'run.move', 'run.purge', 'upload.create',
  'upload.complete', 'upload.abort', 'revision.append', 'qb.append',
  'enrolment.create', 'enrolment.reactivate', 'enrolment.withdraw',
  'enrolment.remove', 'certificate.issue', 'setting.update', 'audit.search',
  'certificate.revoke', 'consent.read', 'incident.open', 'incident.close',
  'revision.build', 'qb.build', 'enrolment.complete', 'enrolment.certify', 'notice.create']));

ALTER TABLE audit_event DROP CONSTRAINT audit_event_object_type_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_object_type_check CHECK (object_type = ANY (ARRAY[
  'user', 'consent', 'role_grant', 'role', 'org', 'course', 'run', 'upload',
  'question_bank', 'enrolment', 'certificate', 'setting', 'job', 'notice']));

ALTER TABLE job DROP CONSTRAINT job_kind_check;
ALTER TABLE job ADD CONSTRAINT job_kind_check CHECK (kind = ANY (ARRAY[
  'revision.build', 'qb.build', 'run.purge', 'run.rebuild_public', 'repo.create',
  'repo.sync_access', 'run.status_move', 'certificate.issue', 'user.erasure',
  'system.identity_lock', 'notice.fanout']));

-- migrate:down
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM audit_event WHERE action IN ('revision.build', 'qb.build', 'enrolment.complete', 'enrolment.certify', 'notice.create')
             OR object_type IN ('job', 'notice')) THEN
    RAISE EXCEPTION 'cannot roll back while audit events use the added actions or object types';
  END IF;
  IF EXISTS (SELECT 1 FROM job WHERE kind = 'notice.fanout') THEN
    RAISE EXCEPTION 'cannot roll back while notice.fanout jobs exist';
  END IF;
END $$;

ALTER TABLE audit_event DROP CONSTRAINT audit_event_action_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_action_check CHECK (action = ANY (ARRAY[
  'user.create', 'user.login', 'user.onboard', 'user.update', 'user.identity_lock',
  'user.identity_correct', 'user.suspend', 'user.unsuspend', 'user.read',
  'user.erasure_request', 'user.erasure_cancel', 'user.erase', 'query.unbounded',
  'consent.grant', 'consent.withdraw', 'role.grant', 'role.revoke', 'role.create',
  'role.update', 'org.update', 'course.create', 'course.update', 'run.create',
  'run.update', 'run.submit', 'run.approve', 'run.reject', 'run.archive',
  'run.suspend', 'run.restore', 'run.move', 'run.purge', 'upload.create',
  'upload.complete', 'upload.abort', 'revision.append', 'qb.append',
  'enrolment.create', 'enrolment.reactivate', 'enrolment.withdraw',
  'enrolment.remove', 'certificate.issue', 'setting.update', 'audit.search',
  'certificate.revoke', 'consent.read', 'incident.open', 'incident.close']));

ALTER TABLE audit_event DROP CONSTRAINT audit_event_object_type_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_object_type_check CHECK (object_type = ANY (ARRAY[
  'user', 'consent', 'role_grant', 'role', 'org', 'course', 'run', 'upload',
  'question_bank', 'enrolment', 'certificate', 'setting']));

ALTER TABLE job DROP CONSTRAINT job_kind_check;
ALTER TABLE job ADD CONSTRAINT job_kind_check CHECK (kind = ANY (ARRAY[
  'revision.build', 'qb.build', 'run.purge', 'run.rebuild_public', 'repo.create',
  'repo.sync_access', 'run.status_move', 'certificate.issue', 'user.erasure',
  'system.identity_lock']));
