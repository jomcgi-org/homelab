-- HOME-1169 (under HOME-1163): the storyboard's withheld flag per issue,
-- and factory_reader's row security on it (decision:
-- https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18491).
-- The storyboard withholds an issue outside its projects or with a
-- private or security label (projects/factory-storyboard/publishrule).
-- The connector applies that rule on each binding's board read
-- (dispatch/deferred.go) and keeps one row per issue here. A security
-- finding re-filed into HOME carries the security label.
--
-- HOME-1163_factory_reader_rows.sql hid rows of INTSEC and HUB issues by
-- key, because this store held no labels. Now a recorded flag decides in
-- factory_reader_embargoed, its extension point, and the key rule stays
-- for an issue with no flag: no binding reads the INTSEC or HUB board, so
-- their rows stay hidden. Every policy and text scan that calls
-- factory_reader_key_hidden or factory_reader_text_hidden follows.
--
-- It also gives factory_reader the planner's history, which HOME-1163
-- withholds, fail closed: planner_run and planner_tracker_attempt move to
-- the embargo-policy rule (below). Views stay withheld: a view reads past
-- row security. Bosun's logins keep their own grants (HOME-1170), by Joe's
-- decision (https://factory-plan.jomcgi.dev/factory/issue/HOME-1169#comment-18693).

SET LOCAL lock_timeout = '10s';

-- The flags and the full planner snapshots live outside public. No
-- factory_sql login may use this schema
-- (TestFactoryReaderReadsNoPrivateRelation); only the owner does.
CREATE SCHEMA factory_private;
REVOKE ALL ON SCHEMA factory_private FROM PUBLIC;

CREATE TABLE factory_private.issue_withheld (
    issue_key text PRIMARY KEY CHECK (issue_key ~ '^[A-Z][A-Z0-9]*-[0-9]+$'),
    issue_id bigint NOT NULL,
    withheld boolean NOT NULL,
    -- project:<key>, label:<name> or absent when withheld; archived or
    -- empty when published.
    reason text NOT NULL DEFAULT '',
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX issue_withheld_issue_id ON factory_private.issue_withheld (issue_id);

-- An issue is embargoed when its recorded flag withholds it, and an INTSEC
-- or HUB key always is: a recorded flag can withhold an issue, never
-- publish one of those. Only HOME-1163's owner-run helpers call it; a
-- reader may not.
CREATE OR REPLACE FUNCTION public.factory_reader_embargoed(issue_key text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(upper($1) ~ '^(INTSEC|HUB)-', false)
        OR coalesce((SELECT w.withheld FROM factory_private.issue_withheld AS w WHERE w.issue_key = upper($1)), false) $$;
REVOKE ALL ON FUNCTION public.factory_reader_embargoed(text) FROM PUBLIC;

-- The issue keys a text names, in upper case. A key may follow a JSON
-- escape, such as \n in a snapshot's text, or a hyphen, such as in a
-- branch name.
CREATE FUNCTION public.factory_reader_issue_keys(body text) RETURNS text[]
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    SET search_path = pg_catalog, pg_temp
    AS $$ SELECT ARRAY(SELECT DISTINCT upper(m[2]) FROM regexp_matches(coalesce($1, ''),
        '(^|[^A-Za-z0-9]|\\[nrtbf]|\\u[0-9A-Fa-f]{4})([A-Za-z][A-Za-z0-9]*-[0-9]+)(?![0-9])', 'g') AS m) $$;
REVOKE ALL ON FUNCTION public.factory_reader_issue_keys(text) FROM PUBLIC;

-- A planner run's triage snapshot lists its batch (Board), the work items
-- it reviews (Delivery, PRs), every open HOME issue (Index) and Joe's
-- decisions; its input snapshot (HOME-40) lists outlier issues. The full
-- snapshots, which the connector sends to the agent and reads its actions
-- against, are kept here with every key they name (keys). planner_run
-- keeps copies without the entries that name a hidden issue, and
-- named_keys: the run's batch keys and every key its copies still name.
-- HOME-40 adds input_snapshot in a migration that sorts after this one,
-- so the trigger reads and writes it by name, never by column.
--
-- A flag change only marks the snapshots that name the key stale (exact
-- keys, through the GIN index). The connector redacts them again after its
-- write commits, in small batches (factory_reader_redact_stale), never in
-- its writer transaction. Until then a run that names a key hidden since
-- its copy was made is hidden on each read (named_keys), and a run whose
-- key was published since lacks that key's entries: both fail closed.
ALTER TABLE public.planner_run ADD COLUMN named_keys text[];

CREATE TABLE factory_private.planner_snapshot (
    run_id text PRIMARY KEY REFERENCES public.planner_run (run_id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    triage jsonb,
    input jsonb,
    keys text[] NOT NULL DEFAULT '{}',
    stale boolean NOT NULL DEFAULT false
);
CREATE INDEX planner_snapshot_keys ON factory_private.planner_snapshot USING gin (keys);
CREATE INDEX planner_snapshot_stale ON factory_private.planner_snapshot (run_id) WHERE stale;

-- A JSON value without the array entries that name a hidden issue
-- (factory_reader_key_hidden). An object entry is redacted first and kept
-- when it then names none; any other entry is kept or dropped whole, so an
-- Index row keeps its field positions.
CREATE FUNCTION public.factory_reader_redact(body jsonb) RETURNS jsonb
    LANGUAGE plpgsql STABLE
    SET search_path = pg_catalog, public, pg_temp
    AS $fn$
BEGIN
    RETURN CASE jsonb_typeof(body)
        WHEN 'object' THEN (SELECT coalesce(jsonb_object_agg(k, public.factory_reader_redact(v)), '{}'::jsonb)
                            FROM jsonb_each(body) AS x (k, v))
        WHEN 'array' THEN (SELECT coalesce(jsonb_agg(r ORDER BY n), '[]'::jsonb)
                           FROM (SELECT CASE WHEN jsonb_typeof(e) = 'object' THEN public.factory_reader_redact(e) ELSE e END, n
                                 FROM jsonb_array_elements(body) WITH ORDINALITY AS x (e, n)) AS y (r, n)
                           WHERE NOT EXISTS (SELECT 1 FROM unnest(public.factory_reader_issue_keys(r::text)) AS k
                                             WHERE public.factory_reader_key_hidden(k)))
        ELSE body END;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_redact(jsonb) FROM PUBLIC;

-- A written snapshot is the full one: it goes to factory_private, and the
-- row keeps the redacted copy. Any other update skips the work, except a
-- redaction of a stale copy (factory.reredact), which starts from the full
-- copy. The connector writes each snapshot once, while it is NULL
-- (dispatch/planner_runs.go), so a write always differs from the old value.
CREATE FUNCTION public.factory_reader_planner_run_keys() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    new_row jsonb := to_jsonb(NEW);
    old_row jsonb := CASE WHEN TG_OP = 'UPDATE' THEN to_jsonb(OLD) ELSE '{}'::jsonb END;
    triage_written boolean := new_row->'triage_snapshot' IS DISTINCT FROM coalesce(old_row->'triage_snapshot', 'null');
    input_written boolean := coalesce(new_row->'input_snapshot', 'null') IS DISTINCT FROM coalesce(old_row->'input_snapshot', 'null');
    full_triage jsonb;
    full_input jsonb;
    triage_copy jsonb;
    input_copy jsonb;
    stored boolean;
    keys text[] := '{}';
BEGIN
    IF TG_OP = 'UPDATE' AND NOT triage_written AND NOT input_written
       AND coalesce(current_setting('factory.reredact', true), '') <> 'on' THEN
        RETURN NEW;
    END IF;
    SELECT s.triage, s.input INTO full_triage, full_input FROM factory_private.planner_snapshot AS s WHERE s.run_id = NEW.run_id;
    stored := FOUND;
    IF triage_written OR NOT stored THEN
        full_triage := nullif(new_row->'triage_snapshot', 'null');
    END IF;
    IF input_written OR NOT stored THEN
        full_input := nullif(new_row->'input_snapshot', 'null');
    END IF;
    -- The batch: a hidden key here hides the whole run.
    IF jsonb_typeof(full_triage->'Board') = 'object' THEN
        keys := keys || ARRAY(SELECT jsonb_object_keys(full_triage->'Board'));
    END IF;
    IF jsonb_typeof(full_triage->'Delivery') = 'array' THEN
        keys := keys || ARRAY(SELECT jsonb_array_elements_text(full_triage->'Delivery'));
    END IF;
    IF jsonb_typeof(full_triage->'PRs') = 'array' THEN
        keys := keys || ARRAY(SELECT p->>'Issue' FROM jsonb_array_elements(full_triage->'PRs') AS p);
    END IF;
    triage_copy := public.factory_reader_redact(full_triage);
    input_copy := public.factory_reader_redact(full_input);
    keys := keys || public.factory_reader_issue_keys(coalesce(triage_copy::text, '') || ' ' || coalesce(input_copy::text, ''));
    INSERT INTO factory_private.planner_snapshot (run_id, triage, input, keys, stale)
    VALUES (NEW.run_id, full_triage, full_input,
            public.factory_reader_issue_keys(coalesce(full_triage::text, '') || ' ' || coalesce(full_input::text, '')), false)
    ON CONFLICT (run_id) DO UPDATE SET triage = EXCLUDED.triage, input = EXCLUDED.input, keys = EXCLUDED.keys, stale = false;
    NEW := jsonb_populate_record(NEW, jsonb_build_object(
        'triage_snapshot', triage_copy,
        'input_snapshot', input_copy,
        'named_keys', to_jsonb(ARRAY(SELECT DISTINCT upper(k) FROM unnest(keys) AS k WHERE k IS NOT NULL AND k <> '' ORDER BY 1))));
    RETURN NEW;
END
$fn$;

CREATE TRIGGER planner_run_named_keys BEFORE INSERT OR UPDATE ON public.planner_run
    FOR EACH ROW EXECUTE FUNCTION public.factory_reader_planner_run_keys();

-- A flag change marks stale the snapshots that name a key whose effective
-- state changed (factory_reader_embargoed: an INTSEC or HUB key is always
-- withheld). A change of reason or issue ID, or a first published row,
-- marks nothing.
CREATE FUNCTION public.factory_reader_mark_stale() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    changed text[];
BEGIN
    IF TG_OP = 'INSERT' THEN
        SELECT array_agg(n.issue_key) INTO changed FROM new_rows AS n
        WHERE n.withheld AND n.issue_key !~ '^(INTSEC|HUB)-';
    ELSIF TG_OP = 'DELETE' THEN
        SELECT array_agg(o.issue_key) INTO changed FROM old_rows AS o
        WHERE o.withheld AND o.issue_key !~ '^(INTSEC|HUB)-';
    ELSE
        SELECT array_agg(coalesce(n.issue_key, o.issue_key)) INTO changed
        FROM new_rows AS n FULL JOIN old_rows AS o ON o.issue_key = n.issue_key
        WHERE coalesce(n.withheld, false) IS DISTINCT FROM coalesce(o.withheld, false)
          AND coalesce(n.issue_key, o.issue_key) !~ '^(INTSEC|HUB)-';
    END IF;
    IF changed IS NOT NULL THEN
        UPDATE factory_private.planner_snapshot SET stale = true WHERE keys && changed AND NOT stale;
    END IF;
    RETURN NULL;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_mark_stale() FROM PUBLIC;
CREATE TRIGGER issue_withheld_inserted AFTER INSERT ON factory_private.issue_withheld
    REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.factory_reader_mark_stale();
CREATE TRIGGER issue_withheld_updated AFTER UPDATE ON factory_private.issue_withheld
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.factory_reader_mark_stale();
CREATE TRIGGER issue_withheld_deleted AFTER DELETE ON factory_private.issue_withheld
    REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION public.factory_reader_mark_stale();

-- Redacts up to batch stale copies again and returns how many. The
-- connector calls it after its flag write commits (dispatch/deferred.go);
-- concurrent callers skip each other's rows.
CREATE FUNCTION public.factory_reader_redact_stale(batch integer) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    done integer;
BEGIN
    PERFORM set_config('factory.reredact', 'on', true);
    WITH picked AS (
        SELECT s.run_id FROM factory_private.planner_snapshot AS s
        WHERE s.stale ORDER BY s.run_id LIMIT batch FOR UPDATE SKIP LOCKED)
    UPDATE public.planner_run AS p SET named_keys = p.named_keys FROM picked WHERE p.run_id = picked.run_id;
    GET DIAGNOSTICS done = ROW_COUNT;
    PERFORM set_config('factory.reredact', 'off', true);
    RETURN done;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_redact_stale(integer) FROM PUBLIC;

-- Existing planner runs: their full copies, all stale. Until the connector
-- redacts them, named_keys is NULL, so no reader sees them, and the
-- migration does no redaction in its transaction.
INSERT INTO factory_private.planner_snapshot (run_id, triage, input, keys, stale)
SELECT p.run_id, nullif(to_jsonb(p)->'triage_snapshot', 'null'), nullif(to_jsonb(p)->'input_snapshot', 'null'),
       public.factory_reader_issue_keys(coalesce((to_jsonb(p)->'triage_snapshot')::text, '') || ' ' || coalesce((to_jsonb(p)->'input_snapshot')::text, '')),
       true
FROM public.planner_run AS p;

-- The planner runs a reader sees, as a set built once per statement, as
-- HOME-1163's delivery-chain sets are. A run shows only when it names no
-- hidden key now (its batch, and every key its redacted copies name: a key
-- hidden after the copy was made hides the run), holds no model text the
-- connector has not processed (final_message), and its failure, if any, is
-- one of the connector's own messages, never a kagent task's error text. A
-- new failure message stays hidden until it is listed here. A run with no
-- named_keys (not redacted yet) is hidden. Each distinct key is tested
-- once: both CTEs are materialized, so the planner cannot test keys per
-- row. It returns planner run IDs only.
CREATE FUNCTION public.factory_reader_visible_planner_runs() RETURNS SETOF text
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
    WITH named AS MATERIALIZED (
        SELECT DISTINCT upper(n) AS key FROM public.planner_run AS p, unnest(p.named_keys) AS n),
    hidden AS MATERIALIZED (
        SELECT named.key FROM named WHERE public.factory_reader_key_hidden(named.key))
    SELECT p.run_id FROM public.planner_run AS p
    WHERE p.named_keys IS NOT NULL AND p.final_message IS NULL
      AND (p.failure IS NULL OR p.failure ~ '^(planner run timed out|itsaplan run is no longer active|triage snapshot credential refusal limit|send outcome unknown|kagent did not accept the planner message|kagent agent [a-z0-9.-]+/[a-z0-9.-]+ not found|kagent rejected the planner message|planner task is gone|planner returned no final message)$')
      AND NOT EXISTS (SELECT 1 FROM unnest(p.named_keys) AS n JOIN hidden ON hidden.key = upper(n))
    $$;
REVOKE ALL ON FUNCTION public.factory_reader_visible_planner_runs() FROM PUBLIC;

-- EXECUTE on the planner set for one login, before factory_reader_provision
-- makes the policies that call it (migrations.ProvisionReaders). It does
-- nothing while the role does not exist.
CREATE FUNCTION public.factory_reader_provision_withheld(reader name) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader)
       OR has_function_privilege(reader, 'public.factory_reader_visible_planner_runs()', 'EXECUTE') THEN
        RETURN 0;
    END IF;
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.factory_reader_visible_planner_runs() TO %I', reader);
    RETURN 1;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_provision_withheld(name) FROM PUBLIC;

-- HOME-1163's reviewed allowlist, with planner_run and
-- planner_tracker_attempt moved from withheld to the embargo-policy rule.
-- The rest is unchanged.
CREATE OR REPLACE FUNCTION public.factory_reader_relations() RETURNS TABLE (relname name, rule text)
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT relname::name, rule FROM (VALUES
        -- Embargo row policy (factory_reader_provision makes it): the
        -- delivery chain, review history, token use and triage state.
        ('repo_binding', 'embargo policy'), ('work_item', 'embargo policy'),
        ('run', 'embargo policy'), ('delivery_attempt', 'embargo policy'),
        ('codex_call', 'embargo policy'), ('codex_usage', 'embargo policy'),
        ('pull_request', 'embargo policy'), ('review_verdict', 'embargo policy'),
        ('review_event', 'embargo policy'), ('delivery_outcome', 'embargo policy'),
        ('merge_lesson', 'embargo policy'), ('triage_index', 'embargo policy'),
        ('triage_action', 'embargo policy'), ('planner_proposal', 'embargo policy'),
        ('joe_decision', 'embargo policy'),
        -- The planner's history (HOME-1169).
        ('planner_run', 'embargo policy'), ('planner_tracker_attempt', 'embargo policy'),
        -- Reviewed: schedule config from the chart. Its namespace is a
        -- proposal fingerprint prefix (homelab:delivery), not a kagent
        -- namespace.
        ('planner_schedule', 'reviewed: no sensitive data'),
        -- Withheld: no agent needs them, or a rule could not check every
        -- link cheaply.
        -- Owner-run views read past row security.
        ('accepted_actor_call', 'withheld'), ('arm_delivery_results', 'withheld'),
        ('bosun_request_status', 'withheld'), ('pr_delivery_results', 'withheld'),
        ('storyboard_delivery', 'withheld'), ('triage_override', 'withheld'),
        ('storyboard_messages', 'withheld'), ('storyboard_prose_messages', 'withheld'),
        ('storyboard_pull_requests', 'withheld'), ('storyboard_reviews', 'withheld'),
        ('storyboard_task_messages', 'withheld'), ('storyboard_tasks', 'withheld'),
        ('triage_run', 'withheld'),
        -- Storyboard messages of any project.
        ('storyboard_approved_message', 'withheld'),
        -- Discord requests: a request before it is filed has no issue, and
        -- the agent column marks gloves-off rows.
        ('bosun_request', 'withheld'),
        -- Rows that name a run, an attempt, a namespace or an issue ID in
        -- a payload or in more than one column.
        ('task_transcript', 'withheld'), ('outbox', 'withheld'), ('alert_ticket', 'withheld'),
        ('deferred_fence', 'withheld'), ('triage_digest', 'withheld'), ('cancellation', 'withheld'),
        ('admission_read', 'withheld'), ('task_metadata_read', 'withheld'),
        ('unassigned_worker_loss', 'withheld'), ('worker_fence', 'withheld'),
        ('scoped_worker_fence', 'withheld'), ('worker_deletion', 'withheld'),
        ('worker_pool_capacity', 'withheld'), ('delivery_read', 'withheld'),
        ('human_gate_issue', 'withheld'), ('human_gate_attempt', 'withheld'),
        ('pending_merge_review', 'withheld'), ('recovery_hold', 'withheld'),
        ('session_deletion', 'withheld'), ('assessment', 'withheld'),
        ('activation_followup', 'withheld'), ('renovate_major', 'withheld'),
        ('triage_read', 'withheld'),
        -- GitHub facts and receipts, Renovate payloads: PR and repository
        -- data with no issue filter.
        ('github_fact', 'withheld'), ('github_receipt', 'withheld'), ('renovate_attempt', 'withheld'),
        -- A grant block's scope names an agent namespace, and its reason
        -- is error text.
        ('grant_block', 'withheld'),
        -- Send ledgers and writer leases.
        ('notify_attempt', 'withheld'), ('outbox_kind', 'withheld'), ('quota_read', 'withheld'),
        ('reaper_writer', 'withheld'), ('status_read', 'withheld'), ('stopped_pr_attempt', 'withheld'),
        ('writer', 'withheld'), ('schema_migrations', 'withheld')
    ) AS t (relname, rule)
    $$;

-- HOME-1163's reviewed row rules, with the planner's two. The rest is
-- unchanged.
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
        ('planner_proposal', 'issue_key IS NOT NULL AND NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', title, fingerprint))'),
        -- A CHECK allows HOME keys only; the key check hides a HOME issue
        -- that the delivery chain hides.
        ('joe_decision', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', new_value, old_value, joe_words, refusal, rationale))'),
        -- HOME-1169: a planner run through its set; its snapshots are the
        -- redacted copies.
        ('planner_run', 'run_id IN (SELECT public.factory_reader_visible_planner_runs())'),
        -- A tracker call follows its run and its proposal. Its resource is
        -- a project key, a search marker or, for GetIssue, an issue ID,
        -- shown only with a visible work item or triage row.
        ('planner_tracker_attempt', 'run_id IN (SELECT public.factory_reader_visible_planner_runs()) AND EXISTS (SELECT 1 FROM public.planner_proposal AS p WHERE p.run_id = planner_tracker_attempt.run_id AND p.fingerprint = planner_tracker_attempt.fingerprint) AND (operation <> ''GetIssue'' OR EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.issue_id::text = planner_tracker_attempt.resource) OR EXISTS (SELECT 1 FROM public.triage_index AS t WHERE t.issue_id::text = planner_tracker_attempt.resource)) AND NOT public.factory_reader_text_hidden(concat_ws('' '', resource, fingerprint))')
    ) AS t (tbl, visible)
    $$;
