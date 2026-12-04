SET LOCAL lock_timeout = '10s';

-- The policy can call this by OID. Reader logins have no USAGE on
-- factory_private, so they cannot call it directly to probe work items.
CREATE FUNCTION factory_private.outbox_work_visible(work_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT CASE WHEN pg_input_is_valid($1, 'bigint')
        THEN public.factory_reader_work_item_visible($1::bigint) ELSE false END $$;

ALTER TABLE public.outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY outbox_rows ON public.outbox USING (true) WITH CHECK (true);
-- Match login names so the policy also covers readers provisioned later.
CREATE POLICY outbox_work_item ON public.outbox AS RESTRICTIVE FOR SELECT
    USING (session_user NOT IN ('factory_reader', 'bosun_reader', 'bosun_gloves_reader')
        OR NOT (payload ? 'WorkID')
        OR factory_private.outbox_work_visible(payload ->> 'WorkID'));
