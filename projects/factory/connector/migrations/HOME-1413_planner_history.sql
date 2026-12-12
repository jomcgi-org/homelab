-- Evaluate all links in one statement snapshot. Unclassified issue keys
-- and runs with opaque inputs, private conversations or unfiled proposals
-- stay withheld. Visibility is evaluated on read, including after a flag change.
SET LOCAL lock_timeout = '10s';

CREATE FUNCTION factory_private.planner_text_confirmed(body text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT NOT EXISTS (
        SELECT FROM regexp_matches(upper(body), '(?<![A-Z0-9])([A-Z][A-Z0-9]*-[0-9]+)', 'g') AS k
        WHERE NOT EXISTS (
            SELECT FROM factory_private.issue_withheld w
            WHERE w.issue_key = k[1] AND NOT w.withheld
              AND NOT public.factory_reader_key_hidden(w.issue_key)))
    $$;
GRANT EXECUTE ON FUNCTION factory_private.planner_text_confirmed(text) TO PUBLIC;

CREATE FUNCTION factory_private.planner_run_visible(id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT EXISTS (
        SELECT FROM public.planner_run r
        WHERE r.run_id = $1 AND r.finished_at IS NOT NULL AND NOT r.conversation
          AND r.opening_message IS NULL AND r.continuation IS NULL
          AND r.triage_snapshot IS NULL AND coalesce(r.input_snapshot, '{}'::jsonb) = '{}'::jsonb
          AND (r.run_id = 'itsaplan-' || r.itsaplan_run_id::text
               OR factory_private.planner_text_confirmed(r.run_id))
          AND (r.message_id IS NULL OR r.message_id = 'planner-' || encode(sha256(convert_to(r.run_id, 'UTF8')), 'hex')
               OR factory_private.planner_text_confirmed(r.message_id))
          -- Recognize generated session and task handles. Check other values for issue links.
          AND (r.context_id = 'ctx-planner-' || encode(sha256(convert_to(r.run_id, 'UTF8')), 'hex')
               OR r.context_id ~ '^ctx-[0-9]+$' OR pg_input_is_valid(r.context_id, 'uuid')
               OR factory_private.planner_text_confirmed(r.context_id))
          AND (r.task_id ~ '^task-[0-9]+$' OR pg_input_is_valid(r.task_id, 'uuid')
               OR factory_private.planner_text_confirmed(r.task_id))
          AND factory_private.planner_text_confirmed(
              (to_jsonb(r) - ARRAY['run_id', 'message_id', 'context_id', 'task_id'])::text)
          AND EXISTS (SELECT FROM public.planner_proposal p WHERE p.run_id = r.run_id)
          AND NOT EXISTS (
              SELECT FROM public.planner_proposal p
              WHERE p.run_id = r.run_id AND (
                  NOT factory_private.planner_text_confirmed((to_jsonb(p) - 'run_id')::text)
                  OR NOT EXISTS (SELECT FROM factory_private.issue_withheld w
                                 WHERE w.issue_key = p.issue_key AND w.issue_id = p.issue_id
                                   AND NOT w.withheld AND NOT factory_private.factory_reader_key_hidden(w.issue_key))))
          AND NOT EXISTS (
              SELECT FROM public.planner_tracker_attempt a
              WHERE a.run_id = r.run_id AND NOT CASE a.operation
                  WHEN 'GetIssue' THEN EXISTS (
                      SELECT FROM public.planner_proposal p
                      WHERE p.run_id = a.run_id AND p.fingerprint = a.fingerprint
                        AND p.issue_id::text = a.resource)
                  WHEN 'CreateIssue' THEN a.resource = 'HOME'
                  WHEN 'GetProject' THEN a.resource = 'HOME'
                  WHEN 'SearchIssues' THEN a.resource ~ '^factory-planner-[a-f0-9]{64}$'
                  ELSE false END))
    $$;
GRANT EXECUTE ON FUNCTION factory_private.planner_run_visible(text) TO PUBLIC;

-- Hold source writers until both the initial copy and its maintenance triggers
-- commit. Subsequent writes update only their own projection, in the same
-- transaction. No worker locks both projections or consumes stale marks.
LOCK TABLE public.planner_run, public.planner_tracker_attempt IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE public.planner_run_history AS
SELECT run_id, schedule, started_at, finished_at, input_tokens, output_tokens FROM public.planner_run;
ALTER TABLE public.planner_run_history ADD PRIMARY KEY (run_id);

CREATE FUNCTION factory_private.sync_planner_run_history() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF TG_OP = 'TRUNCATE' THEN
        TRUNCATE public.planner_run_history;
        RETURN NULL;
    END IF;
    IF TG_OP IN ('DELETE', 'UPDATE') THEN
        DELETE FROM public.planner_run_history
        WHERE run_id = OLD.run_id;
    END IF;
    IF TG_OP IN ('INSERT', 'UPDATE') THEN
        INSERT INTO public.planner_run_history (run_id, schedule, started_at, finished_at, input_tokens, output_tokens)
        VALUES (NEW.run_id, NEW.schedule, NEW.started_at, NEW.finished_at, NEW.input_tokens, NEW.output_tokens);
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER sync_planner_run_history
AFTER INSERT OR UPDATE OF run_id, schedule, started_at, finished_at, input_tokens, output_tokens OR DELETE ON public.planner_run
FOR EACH ROW EXECUTE FUNCTION factory_private.sync_planner_run_history();
CREATE TRIGGER truncate_planner_run_history AFTER TRUNCATE ON public.planner_run
FOR EACH STATEMENT EXECUTE FUNCTION factory_private.sync_planner_run_history();

CREATE TABLE public.planner_tracker_history AS
SELECT run_id, fingerprint, operation, resource, attempts, last_attempt, refusals FROM public.planner_tracker_attempt;
ALTER TABLE public.planner_tracker_history ADD PRIMARY KEY (run_id, fingerprint, operation, resource);

CREATE FUNCTION factory_private.sync_planner_tracker_history() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF TG_OP = 'TRUNCATE' THEN
        TRUNCATE public.planner_tracker_history;
        RETURN NULL;
    END IF;
    IF TG_OP IN ('DELETE', 'UPDATE') THEN
        DELETE FROM public.planner_tracker_history
        WHERE run_id = OLD.run_id AND fingerprint = OLD.fingerprint AND operation = OLD.operation AND resource = OLD.resource;
    END IF;
    IF TG_OP IN ('INSERT', 'UPDATE') THEN
        INSERT INTO public.planner_tracker_history (run_id, fingerprint, operation, resource, attempts, last_attempt, refusals)
        VALUES (NEW.run_id, NEW.fingerprint, NEW.operation, NEW.resource, NEW.attempts, NEW.last_attempt, NEW.refusals);
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER sync_planner_tracker_history
AFTER INSERT OR UPDATE OF run_id, fingerprint, operation, resource, attempts, last_attempt, refusals OR DELETE ON public.planner_tracker_attempt
FOR EACH ROW EXECUTE FUNCTION factory_private.sync_planner_tracker_history();
CREATE TRIGGER truncate_planner_tracker_history AFTER TRUNCATE ON public.planner_tracker_attempt
FOR EACH STATEMENT EXECUTE FUNCTION factory_private.sync_planner_tracker_history();

ALTER FUNCTION public.factory_reader_relations() RENAME TO factory_reader_base_relations;
CREATE FUNCTION public.factory_reader_relations() RETURNS TABLE (relname name, rule text)
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT * FROM public.factory_reader_base_relations()
    UNION ALL VALUES ('planner_run_history'::name, 'embargo policy'),
                     ('planner_tracker_history'::name, 'embargo policy')
    $$;

CREATE OR REPLACE FUNCTION public.factory_reader_rules() RETURNS TABLE (tbl name, visible text)
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT tbl::name, visible FROM (VALUES
        -- The binding names the project, the namespace and the agent.
        ('repo_binding', 'coalesce(upper(itsaplan_project) NOT IN (''INTSEC'', ''HUB''), false) AND NOT public.factory_reader_embargoed_namespace(kagent_namespace)'),
        -- The delivery chain, through its three predicates.
        -- Short text on each row names no hidden issue (one scan per row).
        ('work_item', 'id IN (SELECT public.factory_reader_visible_work_items()) AND NOT public.factory_reader_text_hidden(concat_ws('' '', blocked_reason, stopped_reason, stopped_by, caller_identity))'),
        ('run', 'id IN (SELECT public.factory_reader_visible_runs()) AND NOT public.factory_reader_text_hidden(concat_ws('' '', stopped_reason, closed_reason, hold_reason))'),
        ('delivery_attempt', 'id IN (SELECT public.factory_reader_visible_attempts()) AND NOT public.factory_reader_text_hidden(concat_ws('' '', error, context, evidence_uri, decision_id))'),
        -- A Codex call names its atespace, its session and its attempt; the
        -- atespace and session must be the attempt's. One with no attempt
        -- (the INTSEC audit, Discord agents) is withheld.
        ('codex_call', 'delivery_attempt_id IN (SELECT public.factory_reader_visible_attempts()) AND public.factory_reader_call_attempt(id) = delivery_attempt_id'),
        ('codex_usage', 'public.factory_reader_call_attempt(call_id) IN (SELECT public.factory_reader_visible_attempts())'),
        -- Rows of a work item; their short text names no hidden issue.
        ('pull_request', 'work_item_id IN (SELECT public.factory_reader_visible_work_items()) AND NOT public.factory_reader_text_hidden(title)'),
        ('delivery_outcome', 'work_item_id IN (SELECT public.factory_reader_visible_work_items())'),
        ('merge_lesson', 'work_item_id IN (SELECT public.factory_reader_visible_work_items()) AND NOT public.factory_reader_text_hidden(lesson)'),
        -- Rows of a pull request; a review event also names its round's run.
        ('review_verdict', 'pull_request_id IN (SELECT p.id FROM public.pull_request AS p WHERE p.work_item_id IN (SELECT public.factory_reader_visible_work_items())) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, summary))'),
        ('review_event', 'pull_request_id IN (SELECT p.id FROM public.pull_request AS p WHERE p.work_item_id IN (SELECT public.factory_reader_visible_work_items())) AND (round_run_id IS NULL OR round_run_id IN (SELECT public.factory_reader_visible_runs())) AND NOT public.factory_reader_text_hidden(concat_ws('' '', source, author))'),
        -- Triage, planner and decision rows name issues by key (a planner
        -- run names a schedule, whose namespace is a fingerprint prefix).
        -- Blockers, summaries, rank lists, earlier state and reasons name
        -- more keys.
        ('triage_index', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, blocked_by, summary))'),
        ('triage_action', 'NOT public.factory_reader_key_hidden(target) AND NOT public.factory_reader_text_hidden(concat_ws('' '', args::text, state_before::text, reason)) AND (overrides IS NULL OR EXISTS (SELECT 1 FROM public.joe_decision AS d WHERE d.id = triage_action.overrides))'),
        -- An unfiled proposal has no issue yet: withheld.
        ('planner_run_history', 'factory_private.planner_run_visible(run_id)'),
        ('planner_tracker_history', 'run_id IN (SELECT run_id FROM public.planner_run_history)'),
        ('planner_proposal', 'run_id IN (SELECT run_id FROM public.planner_run_history) AND issue_key IS NOT NULL AND NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, fingerprint))'),
        -- A CHECK allows HOME keys only; the key check hides a HOME issue
        -- that the delivery chain hides.
        ('joe_decision', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', new_value, old_value, joe_words, refusal, rationale))')
    ) AS t (tbl, visible)
    $$;
