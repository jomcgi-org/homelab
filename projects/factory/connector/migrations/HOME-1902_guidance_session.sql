-- The connector verifies the session's Agent before it records context_id.
CREATE FUNCTION public.active_tool_guidance_session(session_id text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT EXISTS (
        SELECT FROM public.planner_run
        WHERE schedule = 'tool-guidance' AND finished_at IS NULL
          AND report_status IS NULL AND lower(context_id) = session_id
    )
$$;
REVOKE ALL ON FUNCTION public.active_tool_guidance_session(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.active_tool_guidance_session(text) TO factory_observe;
