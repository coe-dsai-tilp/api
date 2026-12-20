-- Demo data for a local database. Never run it against a shared one.
-- Dates are relative to now(), so the demo works on any day. Safe to re-run.
--
-- What it holds, and what each piece shows:
--   intro-signals   (a3f)  Run 0b2 enrolling, preview/all; Run 0a1 closed (archive)
--   python-basics   (b71)  Run 001 running, enrolment open, capacity 2 (run-full)
--   data-structures (c42)  Run 001 scheduled, enrolment opens in 10 days (enrolment-closed)
--   ml-foundations  (d09)  Run 001 draft only: hidden from the public (404);
--                          dev:priya is its author and sees it (authorization)
--   consent_notices        the platform_use notice that on-boarding must accept

SET timezone = 'Asia/Kolkata';

INSERT INTO platform_setting (key, value) VALUES
  ('consent_notices', '[
    {"purpose": "platform_use", "required": true, "language": "en",
     "notice_version": "https://github.com/coe-dsai-tilp/commons/blob/demo/notices/platform.md",
     "notice_sha256": "1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a7988"},
    {"purpose": "marketing", "required": false, "language": "en",
     "notice_version": "https://github.com/coe-dsai-tilp/commons/blob/demo/notices/marketing.md",
     "notice_sha256": "aa11bb22cc33dd44ee55ff6600778899aa11bb22cc33dd44ee55ff6600778899"}
  ]')
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

INSERT INTO org (id, name, kind, external_ref) VALUES
  ('0e000000-0000-4000-8000-000000000001', 'Indian Institute of Example', 'hei', 'AISHE-U-0123'),
  ('0e000000-0000-4000-8000-000000000002', 'Thapar Demo University', 'hei', NULL)
ON CONFLICT (id) DO NOTHING;

INSERT INTO course (id, org_id, code, slug, title, summary, meta) VALUES
  ('c0000000-0000-4000-8000-000000000001', '0e000000-0000-4000-8000-000000000001', 'a3f', 'intro-signals',
   'Introduction to Signals', 'Sampling, the Fourier transform and filters, from first principles.', '{"level": "ug"}'),
  ('c0000000-0000-4000-8000-000000000002', '0e000000-0000-4000-8000-000000000001', 'b71', 'python-basics',
   'Python for Everyone', 'Programming from zero: values, functions, files and a small project.', '{}'),
  ('c0000000-0000-4000-8000-000000000003', '0e000000-0000-4000-8000-000000000002', 'c42', 'data-structures',
   'Data Structures', 'Lists, trees, heaps and graphs, with their costs.', '{}'),
  ('c0000000-0000-4000-8000-000000000004', '0e000000-0000-4000-8000-000000000002', 'd09', 'ml-foundations',
   'Foundations of Machine Learning', 'Not released yet.', '{}')
ON CONFLICT (id) DO NOTHING;

INSERT INTO run (id, course_id, org_id, code, name, status, starts_at, ends_at, enrol_opens_at, enrol_closes_at,
                 capacity, access_mode, access_audience, revisions, current_rev, meta) VALUES
  -- intro-signals: enrolling now.
  ('d0000000-0000-4000-8000-000000000001', 'c0000000-0000-4000-8000-000000000001', '0e000000-0000-4000-8000-000000000001',
   '0b2', 'Jan 2027 batch', 'enrolling',
   date_trunc('hour', now()) + interval '20 days', date_trunc('hour', now()) + interval '110 days',
   date_trunc('hour', now()) - interval '5 days', date_trunc('hour', now()) + interval '30 days',
   NULL, 'preview', 'all',
   '[{"rev_no": 1, "note": "First upload", "item_ids": ["a3f-0b2-01", "a3f-0b2-02", "a3f-0b2-03", "a3f-0b2-04"]}]', 1,
   '{"language": "en-IN", "reviewer_notes": "staff only"}'),
  -- intro-signals: an earlier batch, closed. Only in the archive.
  ('d0000000-0000-4000-8000-000000000002', 'c0000000-0000-4000-8000-000000000001', '0e000000-0000-4000-8000-000000000001',
   '0a1', 'Jul 2026 batch', 'closed',
   date_trunc('hour', now()) - interval '160 days', date_trunc('hour', now()) - interval '70 days',
   date_trunc('hour', now()) - interval '190 days', date_trunc('hour', now()) - interval '150 days',
   NULL, 'open', 'all',
   '[{"rev_no": 1, "note": "First upload", "item_ids": ["a3f-0a1-01", "a3f-0a1-02"]}]', 1,
   '{"language": "en-IN"}'),
  -- python-basics: running, enrolment still open, only two seats.
  ('d0000000-0000-4000-8000-000000000003', 'c0000000-0000-4000-8000-000000000002', '0e000000-0000-4000-8000-000000000001',
   '001', 'Winter 2026', 'running',
   date_trunc('hour', now()) - interval '10 days', date_trunc('hour', now()) + interval '80 days',
   date_trunc('hour', now()) - interval '30 days', date_trunc('hour', now()) + interval '15 days',
   2, 'open', 'run_auditor',
   '[{"rev_no": 1, "note": "First upload", "item_ids": ["b71-001-01", "b71-001-02", "b71-001-03"]}]', 1,
   '{"language": "hi-IN"}'),
  -- data-structures: approved, enrolment not open yet.
  ('d0000000-0000-4000-8000-000000000004', 'c0000000-0000-4000-8000-000000000003', '0e000000-0000-4000-8000-000000000002',
   '001', 'Spring 2027', 'scheduled',
   date_trunc('hour', now()) + interval '40 days', date_trunc('hour', now()) + interval '130 days',
   date_trunc('hour', now()) + interval '10 days', date_trunc('hour', now()) + interval '45 days',
   NULL, 'closed', NULL,
   '[{"rev_no": 1, "note": "First upload", "item_ids": ["c42-001-01"]}]', 1,
   '{"language": "en-IN"}'),
  -- ml-foundations: a draft. Hidden from everyone but its staff.
  ('d0000000-0000-4000-8000-000000000005', 'c0000000-0000-4000-8000-000000000004', '0e000000-0000-4000-8000-000000000002',
   '001', 'Pilot', 'draft',
   NULL, NULL, NULL, NULL,
   NULL, 'closed', NULL, '[]', NULL, '{}')
ON CONFLICT (id) DO NOTHING;

-- dev:priya, an author on the draft Run. On-boarding finished.
INSERT INTO app_user (id, oidc_subject, legal_name, display_name, date_of_birth, email,
                      onboarding_ends_at, onboarding_finished_at)
VALUES ('a0000000-0000-4000-8000-000000000001', 'dev|priya', 'Priya Tester', 'Patient Priya', '1990-03-14',
        'priya@example.ac.in', now() + interval '7 days', now())
ON CONFLICT (id) DO NOTHING;

INSERT INTO role_grant (id, user_id, role_id, scope_type, scope_id, granted_by)
SELECT 'b0000000-0000-4000-8000-000000000001', 'a0000000-0000-4000-8000-000000000001', id, 'platform', NULL, NULL
  FROM role WHERE name = 'run_auditor'
ON CONFLICT (id) DO NOTHING;

INSERT INTO role_grant (id, user_id, role_id, scope_type, scope_id, granted_by)
SELECT 'b0000000-0000-4000-8000-000000000002', 'a0000000-0000-4000-8000-000000000001', id, 'run',
       'd0000000-0000-4000-8000-000000000005', NULL
  FROM role WHERE name = 'author'
ON CONFLICT (id) DO NOTHING;
