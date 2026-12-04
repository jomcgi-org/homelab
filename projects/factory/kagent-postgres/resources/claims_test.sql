-- Run in a disposable cluster as a superuser.
CREATE DATABASE claims_test;
\connect claims_test
CREATE ROLE kagent_owner;
CREATE ROLE kagent_readwrite;
CREATE ROLE kagent_owner_user LOGIN NOINHERIT IN ROLE kagent_owner;
CREATE SCHEMA kagent AUTHORIZATION kagent_owner;
SET SESSION AUTHORIZATION kagent_owner_user;
\set triage_creator triage-principal
\set audit_creator audit-principal
BEGIN;
\ir setup.psql
COMMIT;
RESET SESSION AUTHORIZATION;

SELECT current_setting('server_version_num')::int < 180000 AS needs_uuid_timestamp \gset
\if :needs_uuid_timestamp
CREATE FUNCTION pg_catalog.uuid_extract_timestamp(uuid) RETURNS timestamptz LANGUAGE sql IMMUTABLE
AS $$ SELECT to_timestamp(('x' || left(replace($1::text, '-', ''), 12))::bit(48)::bigint / 1000.0) $$;
\endif
SET ROLE pg_monitor;
DO $$ BEGIN
  IF EXISTS (SELECT FROM kagent.pending_claims()) THEN
    RAISE EXCEPTION 'fresh database returned claims';
  END IF;
END $$;
RESET ROLE;

SET ROLE kagent_owner;
CREATE TABLE kagent.session (id text, history_id int);
CREATE TABLE kagent.session_task_event
  (history_id int, quiescence_executor_id text, quiescence_pending boolean);
INSERT INTO kagent.session VALUES ('locked', 1), ('idle', 2);
INSERT INTO kagent.session_task_event VALUES
  (1, 'worker', true), (1, 'worker', true), (2, 'other', false), (2, NULL, true);
CREATE TABLE kagent.session_record
  (id uuid, history_id int, user_id text, request_id text, prepared_revision text);
CREATE TABLE kagent.session_task (history_id int, created_at timestamptz);
CREATE TABLE kagent.agent_runtime_revision (revision text, namespace text, agent_name text);
INSERT INTO kagent.agent_runtime_revision VALUES
  ('triage', 'factory-intsec', 'intsec-triage'), ('other', 'factory-intsec', 'other');
INSERT INTO kagent.session_record VALUES
  ('01900000-0000-7000-8000-000000000001', 1, 'triage-principal', 'intsec-triage-good', 'triage'),
  ('01910000-0000-7000-8000-000000000002', 2, 'other', 'intsec-triage-foreign', 'triage'),
  ('01920000-0000-7000-8000-000000000003', 3, 'triage-principal', 'intsec-triage-wrong-agent', 'other');
INSERT INTO kagent.session_task VALUES (1, to_timestamp(10)), (2, to_timestamp(20)), (3, to_timestamp(30));
RESET ROLE;
SET SESSION AUTHORIZATION kagent_owner_user;
BEGIN;
\ir setup.psql
COMMIT;
RESET SESSION AUTHORIZATION;

SET ROLE pg_monitor;
DO $$ BEGIN
  IF NOT EXISTS (SELECT FROM kagent.intsec_last_send() WHERE pool = 'intsec-triage'
      AND accepted_at = 10 AND attempted_at = extract(epoch FROM uuid_extract_timestamp('01900000-0000-7000-8000-000000000001'))) THEN
    RAISE EXCEPTION 'unexpected INTSEC send timestamps';
  END IF;
  IF (SELECT count(*) FROM kagent.pending_claims()) <> 1 OR NOT EXISTS
    (SELECT FROM kagent.pending_claims() WHERE session_id = 'locked' AND executor_id = 'worker') THEN
    RAISE EXCEPTION 'unexpected claim pairs';
  END IF;
END $$;
RESET ROLE;

-- Give schema access so the denial specifically exercises function EXECUTE.
CREATE ROLE claims_reader;
GRANT USAGE ON SCHEMA kagent TO claims_reader;
SET ROLE claims_reader;
DO $$ BEGIN
  PERFORM * FROM kagent.pending_claims();
  RAISE EXCEPTION 'ungranted role could execute pending_claims';
EXCEPTION WHEN insufficient_privilege THEN NULL;
END $$;
RESET ROLE;
