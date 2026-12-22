-- POST /orgs writes the audit action org.create, which neither the Core CHECK
-- nor 20261221000400 lists, so the call always failed. Move to commons with
-- the other additions.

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
  'revision.build', 'qb.build', 'enrolment.complete', 'enrolment.certify', 'notice.create',
  'org.create']));

-- migrate:down
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM audit_event WHERE action = 'org.create') THEN
    RAISE EXCEPTION 'cannot roll back while org.create audit events exist';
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
  'certificate.revoke', 'consent.read', 'incident.open', 'incident.close',
  'revision.build', 'qb.build', 'enrolment.complete', 'enrolment.certify', 'notice.create']));
