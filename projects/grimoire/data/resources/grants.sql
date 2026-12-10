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
-- grimoire_corpus, the corpus read service, reads rows and nothing else: no
-- write on a table and no privilege on a sequence.
--
-- grimoire_chat holds private chat transcripts and stays isolated to
-- grimoire_api alone: grimoire_worker and grimoire_corpus receive no schema,
-- table, sequence or default privileges there.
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
  -- cover the tables pg_restore creates. Once grimoire exists, scope worker
  -- and corpus defaults to schema grimoire so creating grimoire_chat later
  -- grants them nothing.
  IF to_regnamespace('grimoire') IS NULL THEN
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON SCHEMAS FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT USAGE ON SCHEMAS TO grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      REVOKE ALL ON TABLES FROM grimoire_worker, grimoire_corpus;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO grimoire_worker;
    ALTER DEFAULT PRIVILEGES FOR ROLE grimoire_restore
      GRANT SELECT ON TABLES TO grimoire_corpus;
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
      GRANT SELECT ON TABLES TO grimoire_corpus;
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
      EXECUTE format('GRANT USAGE ON SCHEMA %I TO grimoire_corpus', schema_name);
    END IF;
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %I TO grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('GRANT USAGE ON ALL SEQUENCES IN SCHEMA %I TO grimoire_api, grimoire_worker', schema_name);
    EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA %I FROM grimoire_corpus', schema_name);
    EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA %I TO grimoire_corpus', schema_name);
    EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA %I FROM grimoire_corpus', schema_name);
  END LOOP;
END
$grants$;
