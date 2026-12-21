-- Stop-gap for the certificate reads decided for section 5.7 but not yet in
-- api.json/Core migrations. Move to commons/src/migrations after review there.
-- migrate:up
SET LOCAL lock_timeout = '5s';

CREATE TABLE certificate (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enrolment_id uuid NOT NULL UNIQUE REFERENCES enrolment(id) ON DELETE CASCADE,
  serial       text NOT NULL UNIQUE,
  issued_at    timestamptz NOT NULL DEFAULT now(),
  s3_key       text NOT NULL
);
CREATE INDEX certificate_issued_at_idx ON certificate (issued_at DESC, id DESC);

DO $$
DECLARE
  c record;
  updated_definition text;
BEGIN
  FOR c IN
    SELECT conname, pg_get_constraintdef(oid) AS definition
      FROM pg_constraint
     WHERE conrelid = 'enrolment'::regclass AND contype = 'c'
  LOOP
    IF position('status' IN c.definition) > 0
       AND position('completed' IN c.definition) > 0
       AND position('certified' IN c.definition) = 0 THEN
      updated_definition := replace(c.definition, '''completed''', '''completed'', ''certified''');
      EXECUTE format('ALTER TABLE enrolment DROP CONSTRAINT %I', c.conname);
      EXECUTE format('ALTER TABLE enrolment ADD CONSTRAINT %I %s', c.conname, updated_definition);
    END IF;
  END LOOP;
END $$;

-- migrate:down
SET LOCAL lock_timeout = '5s';

DO $$
DECLARE
  c record;
  updated_definition text;
BEGIN
  IF EXISTS (SELECT 1 FROM enrolment WHERE status='certified') THEN
    RAISE EXCEPTION 'cannot remove certified status while certified enrolments exist';
  END IF;
  FOR c IN
    SELECT conname, pg_get_constraintdef(oid) AS definition
      FROM pg_constraint
     WHERE conrelid = 'enrolment'::regclass AND contype = 'c'
  LOOP
    IF position('certified' IN c.definition) > 0
       AND position('completed' IN c.definition) > 0 THEN
      updated_definition := replace(replace(c.definition, ', ''certified''::text', ''), ', ''certified''', '');
      EXECUTE format('ALTER TABLE enrolment DROP CONSTRAINT %I', c.conname);
      EXECUTE format('ALTER TABLE enrolment ADD CONSTRAINT %I %s', c.conname, updated_definition);
    END IF;
  END LOOP;
END $$;

DROP TABLE certificate;
