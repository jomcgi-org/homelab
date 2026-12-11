CREATE OR REPLACE FUNCTION public.grant_factory_sql_readers() RETURNS integer
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    reader text;
    relations text;
    columns_to_grant text;
    made integer := 0;
BEGIN
    FOREACH reader IN ARRAY ARRAY['bosun_reader', 'bosun_gloves_reader'] LOOP
        CONTINUE WHEN NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader);
        IF NOT has_schema_privilege(reader, 'public', 'USAGE') THEN
            EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', reader);
            made := made + 1;
        END IF;
        SELECT string_agg(format('public.%I', c.relname), ', ') INTO relations
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
          AND c.relname NOT IN ('planner_run', 'outbox') AND NOT has_table_privilege(reader, c.oid, 'SELECT')
          -- Skip a relation another role owns, such as an operator's ops_*
          -- copy: the grant would fail and stop the migration. Unowned()
          -- warns about these.
          AND has_table_privilege(current_user, c.oid, 'SELECT WITH GRANT OPTION');
        IF relations IS NOT NULL THEN
            EXECUTE format('GRANT SELECT ON %s TO %I', relations, reader);
            made := made + 1;
        END IF;

        IF has_table_privilege(reader, 'public.planner_run', 'SELECT') THEN
            EXECUTE format('REVOKE SELECT ON public.planner_run FROM %I', reader);
            made := made + 1;
        END IF;
        SELECT string_agg(quote_ident(attname), ', ') INTO columns_to_grant
        FROM pg_attribute
        WHERE attrelid = 'public.planner_run'::regclass AND attnum > 0 AND NOT attisdropped
          AND attname IN ('run_id', 'schedule', 'started_at', 'finished_at', 'input_tokens',
                          'output_tokens', 'dropped', 'deduplicated', 'final_message', 'processed',
                          'itsaplan_run_id', 'itsaplan_attempt', 'trigger', 'message_id', 'context_id',
                          'task_id', 'send_started_at', 'send_attempts', 'heartbeat_at', 'failure',
                          'report_status', 'reported_at', 'report_attempts', 'report_after',
                          'session_deleted_at', 'delete_attempts', 'triage_snapshot', 'input_snapshot',
                          'conversation', 'reply_deadline', 'reply_event_id')
          AND NOT has_column_privilege(reader, attrelid, attnum, 'SELECT');
        IF columns_to_grant IS NOT NULL THEN
            EXECUTE format('GRANT SELECT (%s) ON public.planner_run TO %I', columns_to_grant, reader);
            made := made + 1;
        END IF;
        IF has_table_privilege(reader, 'public.outbox', 'SELECT') THEN
            EXECUTE format('REVOKE SELECT ON public.outbox FROM %I', reader);
            made := made + 1;
        END IF;
        IF has_column_privilege(reader, 'public.outbox', 'last_error', 'SELECT') THEN
            EXECUTE format('REVOKE SELECT (last_error) ON public.outbox FROM %I', reader);
            made := made + 1;
        END IF;
        SELECT string_agg(quote_ident(attname), ', ') INTO columns_to_grant
        FROM pg_attribute
        WHERE attrelid = 'public.outbox'::regclass AND attnum > 0 AND NOT attisdropped
          AND attname NOT IN ('payload', 'last_error')
          AND NOT has_column_privilege(reader, attrelid, attnum, 'SELECT');
        IF columns_to_grant IS NOT NULL THEN
            EXECUTE format('GRANT SELECT (%s) ON public.outbox TO %I', columns_to_grant, reader);
            made := made + 1;
        END IF;
        IF NOT EXISTS (SELECT FROM pg_default_acl d JOIN pg_namespace n ON n.oid = d.defaclnamespace
                       WHERE n.nspname = 'public' AND d.defaclobjtype = 'r'
                       AND d.defaclrole = current_user::text::regrole
                       AND EXISTS (SELECT FROM aclexplode(d.defaclacl) a
                                   WHERE a.grantee = reader::text::regrole AND a.privilege_type = 'SELECT')) THEN
            EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO %I', reader);
            made := made + 1;
        END IF;
    END LOOP;
    RETURN made;
END
$$;

-- Replace existing table grants before the migration commits.
SELECT public.grant_factory_sql_readers();
