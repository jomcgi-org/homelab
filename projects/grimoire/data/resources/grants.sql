-- The runtime logins' database grants. The grimoire-db-grants Job runs this
-- file after every sync as the database owner, grimoire_restore, in one
-- transaction. It replaces any grant made by hand.
--
-- grimoire_api and grimoire_worker read and write rows and call nextval.
-- Neither owns an object or can create one. Sequences get USAGE only:
-- UPDATE allows setval, and a setval could rewind a shared key. The restore
-- runs as the owner, so the default privileges also cover the tables it
-- creates later.
--
-- grimoire_corpus, the corpus read service, reads the shared corpus and
-- nothing else: the tables in the list at the end, and in them no row of an
-- entity that belongs to one campaign (is_global is false). It gets no default
-- privileges, so a new table stays closed to it until the list names it.
--
-- grimoire_chat holds private chat transcripts and stays isolated to
-- grimoire_api alone: grimoire_worker and grimoire_corpus receive no schema,
-- table, sequence or default privileges there.

-- Since version 1.31 the operator takes CONNECT from PUBLIC on a database that
-- it creates, so each login needs its own. PUBLIC keeps TEMPORARY by default,
-- and a temporary table can fill the disk.
DO $connect$
BEGIN
  EXECUTE format('REVOKE CREATE, TEMPORARY ON DATABASE %I FROM PUBLIC', current_database());
  EXECUTE format('REVOKE ALL ON DATABASE %I FROM grimoire_api, grimoire_worker, grimoire_corpus', current_database());
  EXECUTE format('GRANT CONNECT ON DATABASE %I TO grimoire_api, grimoire_worker, grimoire_corpus', current_database());
END
$connect$;

ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  REVOKE ALL ON SCHEMAS FROM grimoire_api;
ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  GRANT USAGE ON SCHEMAS TO grimoire_api;
ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  REVOKE ALL ON TABLES FROM grimoire_api;
ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO grimoire_api;
ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  REVOKE ALL ON SEQUENCES FROM grimoire_api;
ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
  GRANT USAGE ON SEQUENCES TO grimoire_api;

DO $grants$
DECLARE
  schema_name name;
BEGIN
  -- Before the hub dump restores schema grimoire, global default privileges
  -- cover the tables pg_restore creates. Once grimoire exists, scope the
  -- worker's defaults to schema grimoire so creating grimoire_chat later
  -- grants it nothing.
  IF to_regnamespace('grimoire') IS NULL THEN
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON SCHEMAS FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT USAGE ON SCHEMAS TO grimoire_worker;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON TABLES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO grimoire_worker;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON SEQUENCES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT USAGE ON SEQUENCES TO grimoire_worker;
  ELSE
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON SCHEMAS FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON TABLES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON SEQUENCES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA grimoire
      REVOKE ALL ON TABLES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA grimoire
      GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO grimoire_worker;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA grimoire
      REVOKE ALL ON SEQUENCES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA grimoire
      GRANT USAGE ON SEQUENCES TO grimoire_worker;
  END IF;

  FOR schema_name IN
    SELECT nspname FROM pg_namespace
    WHERE nspowner = 'grimoire_restore'::regrole OR nspname = 'public'
  LOOP
    IF schema_name = 'grimoire_chat' THEN
      EXECUTE format('REVOKE ALL ON SCHEMA %I FROM grimoire_api, grimoire_worker, grimoire_corpus', schema_name);
      EXECUTE format('GRANT USAGE ON SCHEMA %I TO grimoire_api', schema_name);
      EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM grimoire_api, grimoire_worker, grimoire_corpus', schema_name);
      EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %I TO grimoire_api', schema_name);
      EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM grimoire_api, grimoire_worker, grimoire_corpus', schema_name);
      EXECUTE format('GRANT USAGE ON ALL SEQUENCES IN SCHEMA %I TO grimoire_api', schema_name);
      EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA %I REVOKE ALL ON TABLES FROM grimoire_worker, grimoire_corpus', schema_name);
      EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore IN SCHEMA %I REVOKE ALL ON SEQUENCES FROM grimoire_worker, grimoire_corpus', schema_name);
      CONTINUE;
    END IF;
    -- PUBLIC keeps USAGE on public, where the operator installs pgvector.
    IF schema_name <> 'public' THEN
      EXECUTE format('REVOKE ALL ON SCHEMA %I FROM grimoire_api, grimoire_worker', schema_name);
      EXECUTE format('GRANT USAGE ON SCHEMA %I TO grimoire_api, grimoire_worker', schema_name);
      EXECUTE format('REVOKE ALL ON SCHEMA %I FROM grimoire_corpus', schema_name);
    END IF;
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %I TO grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('GRANT USAGE ON ALL SEQUENCES IN SCHEMA %I TO grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM grimoire_corpus', schema_name);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM grimoire_corpus', schema_name);
  END LOOP;
END
$grants$;

-- The tables behind the corpus routes, each with the rows that grimoire_corpus
-- sees. Some of them also hold the entities of one campaign, so row security
-- limits the login to shared entities. Row security then needs a policy for
-- every login: grimoire_api and grimoire_worker keep every row. The owner is
-- exempt.
--
-- A policy change locks its table, and page reads queue behind a waiting lock.
-- After 5 seconds the wait fails, and the Job tries again.
SET LOCAL lock_timeout = '5s';
/* invariant: HOME-2264-1 */
DO $corpus$
DECLARE
  -- IN hashes the shared entities once for each query. EXISTS made the graph
  -- of one book 18 times slower on a test corpus of 25,000 entities.
  shared constant text := '%s IN (SELECT id FROM grimoire.entity WHERE is_global)';
  corpus record;
  target regclass;
  policy name;
BEGIN
  IF to_regnamespace('grimoire') IS NULL THEN
    RETURN;
  END IF;
  GRANT USAGE ON SCHEMA grimoire TO grimoire_corpus;
  FOR corpus IN
    SELECT * FROM (VALUES
      -- Books only: every row.
      ('adventure', NULL),
      ('book', NULL),
      ('chunk_extraction', NULL),
      ('knowledge_chunk', NULL),
      -- Shared entities and what hangs off them.
      ('entity', 'is_global'),
      ('chunk_entity_mention', format(shared, 'chunk_entity_mention.entity_id')),
      ('entity_creature', format(shared, 'entity_creature.entity_id')),
      ('entity_location', format(shared, 'entity_location.entity_id')),
      ('entity_npc', format(shared, 'entity_npc.entity_id')),
      ('entity_spell', format(shared, 'entity_spell.entity_id')),
      ('relationship', format(shared, 'relationship.from_entity_id')
        || ' AND ' || format(shared, 'relationship.to_entity_id'))
    ) AS listed (table_name, visible_rows)
  LOOP
    target := to_regclass(format('grimoire.%I', corpus.table_name));
    CONTINUE WHEN target IS NULL;
    EXECUTE format('GRANT SELECT ON %s TO grimoire_corpus', target);
    CONTINUE WHEN corpus.visible_rows IS NULL;
    FOR policy IN SELECT polname FROM pg_policy WHERE polrelid = target LOOP
      EXECUTE format('DROP POLICY %I ON %s', policy, target);
    END LOOP;
    EXECUTE format('CREATE POLICY shared_rows ON %s FOR SELECT TO grimoire_corpus USING (%s)', target, corpus.visible_rows);
    EXECUTE format('CREATE POLICY every_row ON %s TO grimoire_api, grimoire_worker USING (true)', target);
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
  END LOOP;
END
$corpus$;
