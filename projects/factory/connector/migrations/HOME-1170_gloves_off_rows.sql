-- factory-observe's factory_sql (HOME-1170) reads this database with two
-- logins: bosun_reader for the normal agent and bosun_gloves_reader for the
-- gloves-off agent. They get explicit SELECT grants, by default on every
-- later table too, never pg_read_all_data, which also reads pg_authid and
-- pg_statistic. CloudNativePG creates the logins, maybe after the connector
-- migrates, so grant_factory_sql_readers() below grants only to logins
-- that exist, and the connector calls it after each migration and every 5
-- minutes (migrations.GrantReaders). A missing login never fails a
-- migration.
--
-- Gloves-off text never reaches the normal agent (HOME-938). A table that
-- can hold gloves-off text marks each row's agent, and a restrictive policy
-- shows gloves-off rows only to an allow-list of logins. Every other login
-- sees homelab rows only. The owner bypasses row security.
--
-- bosun-requests admits only routed agents' atespaces, and the chart refuses
-- to copy the requests tools to the gloves-off agent
-- (templates/discord-requests.yaml, templates/discord-server-agents.yaml), so
-- every row is homelab today. The marker keeps that true if that changes;
-- bosun-requests must then set agent from the caller's verified atespace.
-- The same filter must then also cover request_status (bosun-requests) and
-- the connector's copies of a request's text: its work_item and HOME issue.
ALTER TABLE public.bosun_request
    ADD COLUMN agent text NOT NULL DEFAULT 'homelab' CHECK (agent IN ('homelab', 'gloves-off'));

ALTER TABLE public.bosun_request ENABLE ROW LEVEL SECURITY;
CREATE POLICY bosun_request_rows ON public.bosun_request USING (true) WITH CHECK (true);
CREATE POLICY bosun_request_gloves_off ON public.bosun_request AS RESTRICTIVE FOR SELECT
    USING (agent = 'homelab' OR session_user IN ('factory_bosun_requests', 'bosun_gloves_reader'));

-- Row security does not filter pg_statistic's sampled values. No factory_sql
-- login reads that catalog; ANALYZE keeps no samples of this text anyway.
ALTER TABLE public.bosun_request
    ALTER COLUMN title SET STATISTICS 0,
    ALTER COLUMN description SET STATISTICS 0;

-- The view reads its table as the owner, past row security, so it filters
-- the same rows itself. security_barrier applies that filter before any
-- caller predicate, so a predicate cannot raise an error on a hidden row.
CREATE OR REPLACE VIEW public.bosun_request_status WITH (security_barrier = true) AS
SELECT r.id, r.guild_id, r.channel_id, r.message_id, r.title, r.state,
       r.issue_key, r.column_name, r.created_at, r.filed_at, r.finished_at,
       r.replied_at, item.state AS work_state, pr.number AS pr_number,
       pr.state AS pr_state, pr.merged_at
FROM public.bosun_request AS r
LEFT JOIN public.work_item AS item ON item.issue_id = r.issue_id
LEFT JOIN public.pull_request AS pr ON pr.work_item_id = item.id
WHERE r.agent = 'homelab'
   OR session_user IN ('factory_connector', 'factory_bosun_requests', 'bosun_gloves_reader');

-- Grants SELECT to each factory_sql login that exists, and returns the
-- number of grants it made. It changes nothing when every grant is in
-- place, so a repeat call writes no catalog row.
CREATE FUNCTION public.grant_factory_sql_readers() RETURNS integer
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    reader text;
    made integer := 0;
BEGIN
    FOREACH reader IN ARRAY ARRAY['bosun_reader', 'bosun_gloves_reader'] LOOP
        CONTINUE WHEN NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader);
        IF NOT has_schema_privilege(reader, 'public', 'USAGE') THEN
            EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', reader);
            made := made + 1;
        END IF;
        IF EXISTS (SELECT FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                   WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
                   AND NOT has_table_privilege(reader, c.oid, 'SELECT')) THEN
            EXECUTE format('GRANT SELECT ON ALL TABLES IN SCHEMA public TO %I', reader);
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
REVOKE ALL ON FUNCTION public.grant_factory_sql_readers() FROM PUBLIC;
