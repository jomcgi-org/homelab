SET LOCAL lock_timeout = '10s';

-- Policies and views bind these functions by OID. The observer can execute
-- those bound expressions but lacks USAGE to resolve a direct call.
CREATE FUNCTION factory_private.factory_reader_key_hidden(text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT public.factory_reader_key_hidden($1) $$;
CREATE FUNCTION factory_private.factory_reader_text_hidden(text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT public.factory_reader_text_hidden($1) $$;
REVOKE ALL ON FUNCTION factory_private.factory_reader_key_hidden(text),
    factory_private.factory_reader_text_hidden(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION factory_private.factory_reader_key_hidden(text),
    factory_private.factory_reader_text_hidden(text) TO factory_observe;

-- Apply the same issue and free-text predicates used by factory_sql.
-- The observer may exist before factory_reader has been provisioned.
DO $$
DECLARE
    rule record;
BEGIN
    FOR rule IN SELECT tbl, visible FROM public.factory_reader_rules()
                WHERE tbl IN ('triage_index', 'triage_action', 'joe_decision')
    LOOP
        EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', rule.tbl);
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public'
                       AND tablename = rule.tbl AND policyname = 'factory_reader_rows') THEN
            EXECUTE format('CREATE POLICY factory_reader_rows ON public.%I USING (true) WITH CHECK (true)', rule.tbl);
        END IF;
        EXECUTE format('CREATE POLICY factory_observe_embargo ON public.%I AS RESTRICTIVE FOR SELECT TO factory_observe USING (%s)',
                       rule.tbl, replace(rule.visible, 'public.factory_reader_', 'factory_private.factory_reader_'));
    END LOOP;
END
$$;

-- Select the first qualifying decision with the owner's complete history.
-- Apply the observer predicates after LIMIT, before exposing the outcome.
CREATE OR REPLACE VIEW public.triage_override WITH (security_barrier = true) AS
SELECT a.id, a.run_id, a.op, a.target AS issue_key,
       CASE a.op WHEN 'set_priority' THEN 'priority' ELSE 'rank' END AS field,
       a.overrides AS decision_id, d.new_value AS joe_value,
       CASE a.op WHEN 'set_priority' THEN a.args->>'priority' END AS triage_value,
       a.reason, a.applied_at,
       n.id AS later_decision_id, n.new_value AS later_value,
       CASE WHEN n.id IS NULL THEN 'standing'
            WHEN a.op = 'set_priority' AND n.new_value = a.args->>'priority' THEN 'confirmed'
            ELSE 'reverted' END AS outcome
FROM public.triage_action AS a
JOIN public.joe_decision AS d ON d.id = a.overrides
LEFT JOIN LATERAL (
    SELECT x.id, x.new_value, x.old_value, x.joe_words, x.refusal, x.rationale FROM public.joe_decision AS x
    WHERE x.issue_key = a.target AND x.state = 'done' AND x.id > a.overrides
      AND x.created_at > a.applied_at
      AND x.field = CASE a.op WHEN 'set_priority' THEN 'priority' ELSE 'rank' END
    ORDER BY x.id LIMIT 1
) AS n ON true
WHERE a.result = 'done' AND a.applied_at IS NOT NULL
  AND (NOT pg_has_role(current_user, 'factory_observe', 'USAGE') OR (
       NOT factory_private.factory_reader_key_hidden(a.target)
       AND NOT factory_private.factory_reader_text_hidden(concat_ws(' ', a.args::text, a.state_before::text, a.reason))
       AND NOT factory_private.factory_reader_key_hidden(d.issue_key)
       AND NOT factory_private.factory_reader_text_hidden(concat_ws(' ', d.new_value, d.old_value, d.joe_words, d.refusal, d.rationale))
       AND NOT factory_private.factory_reader_text_hidden(concat_ws(' ', n.new_value, n.old_value, n.joe_words, n.refusal, n.rationale))
  ));

CREATE OR REPLACE VIEW public.triage_run AS
SELECT run_id, schedule, started_at, finished_at, report_status,
       CASE WHEN failure IS NOT NULL THEN 'failed' END AS failure, dropped
FROM public.planner_run
WHERE triage_snapshot IS NOT NULL;
