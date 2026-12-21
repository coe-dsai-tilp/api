-- Stop-gap for the API's documented qb.build Job kind. Move this migration to
-- commons/src/migrations when the matching Core CHECK change is merged.
-- migrate:up
SET LOCAL lock_timeout = '5s';

DO $$
DECLARE
  c record;
  updated_definition text;
BEGIN
  FOR c IN
    SELECT conname, pg_get_constraintdef(oid) AS definition
      FROM pg_constraint
     WHERE conrelid = 'job'::regclass AND contype = 'c'
  LOOP
    IF position('qb.append' IN c.definition) > 0
       AND position('qb.build' IN c.definition) = 0 THEN
      updated_definition := replace(c.definition, '''qb.append''', '''qb.append'', ''qb.build''');
      EXECUTE format('ALTER TABLE job DROP CONSTRAINT %I', c.conname);
      EXECUTE format('ALTER TABLE job ADD CONSTRAINT %I %s', c.conname, updated_definition);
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
  IF EXISTS (SELECT 1 FROM job WHERE kind = 'qb.build') THEN
    RAISE EXCEPTION 'cannot roll back qb.build while qb.build jobs exist';
  END IF;
  FOR c IN
    SELECT conname, pg_get_constraintdef(oid) AS definition
      FROM pg_constraint
     WHERE conrelid = 'job'::regclass AND contype = 'c'
  LOOP
    IF position('qb.build' IN c.definition) > 0
       AND position('qb.append' IN c.definition) > 0 THEN
      updated_definition := replace(c.definition, ', ''qb.build''', '');
      EXECUTE format('ALTER TABLE job DROP CONSTRAINT %I', c.conname);
      EXECUTE format('ALTER TABLE job ADD CONSTRAINT %I %s', c.conname, updated_definition);
    END IF;
  END LOOP;
END $$;
