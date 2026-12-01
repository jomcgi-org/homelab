ALTER TABLE public.codex_usage
    ADD COLUMN model text,
    ADD COLUMN service_tier text;

CREATE FUNCTION public.record_codex_usage(bigint, text, bigint, bigint, bigint, text, text) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    INSERT INTO public.codex_usage (call_id, response_id, input_tokens, cached_input_tokens, output_tokens, model, service_tier)
    VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, '')) ON CONFLICT DO NOTHING
$$;

REVOKE ALL ON FUNCTION public.record_codex_usage(bigint, text, bigint, bigint, bigint, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.record_codex_usage(bigint, text, bigint, bigint, bigint, text, text) TO factory_broker_accounting;
