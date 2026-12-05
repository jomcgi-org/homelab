ALTER TABLE triage_index ADD COLUMN IF NOT EXISTS rejected boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS rejection_reason text;

-- A database that ran the earlier rejected-flag migration can still
-- have rationale in the legacy digest column.
UPDATE triage_index SET rejection_reason=summary, summary=NULL, summary_sha256=NULL
WHERE rejected AND rejection_reason IS NULL;

-- Readers of index rows must pass the same free-text embargo for the
-- rationale as for the ordinary summary. This includes future logins.
DROP POLICY IF EXISTS triage_rejection_visibility ON public.triage_index;
CREATE POLICY triage_rejection_visibility ON public.triage_index
    AS RESTRICTIVE FOR SELECT TO PUBLIC
    USING (rejection_reason IS NULL OR NOT factory_private.factory_reader_text_hidden(rejection_reason));

-- Include the rationale in the rule whose predicate the reader verifies and repairs.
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
        ('triage_index', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, blocked_by, summary, rejection_reason))'),
        ('triage_action', 'NOT public.factory_reader_key_hidden(target) AND NOT public.factory_reader_text_hidden(concat_ws('' '', args::text, state_before::text, reason)) AND (overrides IS NULL OR EXISTS (SELECT 1 FROM public.joe_decision AS d WHERE d.id = triage_action.overrides))'),
        -- An unfiled proposal has no issue yet: withheld.
        ('planner_proposal', 'issue_key IS NOT NULL AND NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, fingerprint))'),
        -- A CHECK allows HOME keys only; the key check hides a HOME issue
        -- that the delivery chain hides.
        ('joe_decision', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', new_value, old_value, joe_words, refusal, rationale))')
    ) AS t (tbl, visible)
    $$;

-- Pending reservations need the original comparison inputs until filing.
ALTER TABLE planner_proposal ADD COLUMN IF NOT EXISTS filing_input bytea;
CREATE POLICY planner_pending_input_visibility ON planner_proposal
    AS RESTRICTIVE FOR SELECT TO PUBLIC USING (filing_input IS NULL);
