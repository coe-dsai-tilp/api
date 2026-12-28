-- Setup for the Postman folders 6 to 12 (Runs, content, settings, audit,
-- internal API, uploads and progress). Run it after the demo seed, and again
-- before each run of the collection: it resets the QA Run to submitted, and
-- frees the places that folder 12's learners took in b71-001. Development only.
--
--   psql -h localhost -U postgres -d commons_dev -f postman/qa-setup.sql
--
-- What it makes:
--   dev:qa_author    author of the Course ml-foundations (d09)
--   dev:qa_mod       course_moderator of d09
--   dev:qa_admin     org_admin of Thapar Demo University (the Org of d09)
--   dev:qa_padmin    platform_admin and log_auditor at platform scope
--   dev:qa_stranger  on-boarded, no roles
--   Run d09-e0e      submitted, with revision 1 holding four items:
--                    01 teaser, 02 preview, 03 a lecture (no schedule entry, so it
--                    opens with the Run), 04 hidden. Enrolment is open; the
--                    Run starts in 3 days.
-- Revision 1 is written once; run.revisions is append-only.

SET timezone = 'Asia/Kolkata';

INSERT INTO app_user (id, oidc_subject, legal_name, display_name, date_of_birth, email,
                      onboarding_ends_at, onboarding_finished_at) VALUES
  ('a0000000-0000-4000-8000-0000000000a1', 'dev|qa_author',   'QA Author',    'QA Author',    '1990-01-01', 'qa_author@example.ac.in',   now() + interval '7 days', now()),
  ('a0000000-0000-4000-8000-0000000000a2', 'dev|qa_mod',      'QA Moderator', 'QA Moderator', '1990-01-01', 'qa_mod@example.ac.in',      now() + interval '7 days', now()),
  ('a0000000-0000-4000-8000-0000000000a3', 'dev|qa_admin',    'QA Org Admin', 'QA Org Admin', '1990-01-01', 'qa_admin@example.ac.in',    now() + interval '7 days', now()),
  ('a0000000-0000-4000-8000-0000000000a4', 'dev|qa_padmin',   'QA Platform',  'QA Platform',  '1990-01-01', 'qa_padmin@example.ac.in',   now() + interval '7 days', now()),
  ('a0000000-0000-4000-8000-0000000000a5', 'dev|qa_stranger', 'QA Stranger',  'QA Stranger',  '1990-01-01', 'qa_stranger@example.ac.in', now() + interval '7 days', now())
ON CONFLICT (oidc_subject) DO NOTHING;

INSERT INTO role_grant (id, user_id, role_id, scope_type, scope_id)
SELECT g.id::uuid, u.id, r.id, g.scope_type, g.scope_id::uuid
  FROM (VALUES
    ('b0000000-0000-4000-8000-0000000000a1', 'dev|qa_author',   'author',           'course',   'c0000000-0000-4000-8000-000000000004'),
    ('b0000000-0000-4000-8000-0000000000a2', 'dev|qa_mod',      'course_moderator', 'course',   'c0000000-0000-4000-8000-000000000004'),
    ('b0000000-0000-4000-8000-0000000000a3', 'dev|qa_admin',    'org_admin',        'org',      '0e000000-0000-4000-8000-000000000002'),
    ('b0000000-0000-4000-8000-0000000000a4', 'dev|qa_padmin',   'platform_admin',   'platform', NULL),
    ('b0000000-0000-4000-8000-0000000000a5', 'dev|qa_padmin',   'log_auditor',      'platform', NULL)
  ) AS g(id, sub, role, scope_type, scope_id)
  JOIN app_user u ON u.oidc_subject = g.sub
  JOIN role r ON r.name = g.role
ON CONFLICT (id) DO NOTHING;

INSERT INTO run (id, course_id, org_id, code, name, status, starts_at, ends_at, enrol_opens_at, enrol_closes_at,
                 access_mode, access_audience, revisions, current_rev, meta)
VALUES ('d0000000-0000-4000-8000-0000000000e1', 'c0000000-0000-4000-8000-000000000004',
        '0e000000-0000-4000-8000-000000000002', 'e0e', 'QA Run', 'submitted',
        date_trunc('hour', now()) + interval '3 days', date_trunc('hour', now()) + interval '60 days',
        date_trunc('hour', now()) - interval '1 day',  date_trunc('hour', now()) + interval '30 days',
        'preview', 'all',
        jsonb_build_array(jsonb_build_object(
          'rev_no', 1, 's3_prefix', 'runs/qa/1/', 'note', 'QA upload',
          'item_ids', '["d09-e0e-01", "d09-e0e-02", "d09-e0e-03", "d09-e0e-04"]'::jsonb,
          'manifest', '{"items": [
             {"item_id": "d09-e0e-01", "title": "Welcome", "kind": "page",  "path": "intro/",      "flags": {"teaser": true}},
             {"item_id": "d09-e0e-02", "title": "Sample",  "kind": "video", "path": "w1/sample/",  "flags": {"preview": true}},
             {"item_id": "d09-e0e-03", "title": "Lecture", "kind": "video", "path": "w1/lecture/", "flags": {}},
             {"item_id": "d09-e0e-04", "title": "Old",     "kind": "page",  "path": "old/",        "flags": {"hidden": true}}]}'::jsonb)),
        1, '{}')
ON CONFLICT (id) DO UPDATE SET
  status = 'submitted', approved_by = NULL, approved_at = NULL, meta = '{}',
  access_mode = 'preview', access_audience = 'all',
  starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at,
  enrol_opens_at = EXCLUDED.enrol_opens_at, enrol_closes_at = EXCLUDED.enrol_closes_at;

-- Folder 12 enrols a fresh learner (dev:pm_p_<time>) in b71-001, which holds
-- two learners, and completes the enrolment. Remove those enrolments, so the
-- folder can run again.
DELETE FROM progress    WHERE enrolment_id IN (SELECT e.id FROM enrolment e JOIN app_user u ON u.id = e.user_id WHERE u.oidc_subject LIKE 'dev|pm\_p\_%');
DELETE FROM attempt     WHERE enrolment_id IN (SELECT e.id FROM enrolment e JOIN app_user u ON u.id = e.user_id WHERE u.oidc_subject LIKE 'dev|pm\_p\_%');
DELETE FROM certificate WHERE enrolment_id IN (SELECT e.id FROM enrolment e JOIN app_user u ON u.id = e.user_id WHERE u.oidc_subject LIKE 'dev|pm\_p\_%');
DELETE FROM enrolment   WHERE user_id IN (SELECT id FROM app_user WHERE oidc_subject LIKE 'dev|pm\_p\_%');
