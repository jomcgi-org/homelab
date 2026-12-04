-- factory_reader (HOME-1163) is factory_sql's login for the coder, reviewer
-- and planner agents. Like bosun_reader (HOME-1170_gloves_off_rows.sql) it
-- holds no role and reads factory_connector by explicit SELECT grants. The
-- reviewer writes public comments, so this login never reads embargoed
-- security work: the storyboard publishes no HUB issue and no INTSEC issue
-- until it is Done and live for 7 days (decision:
-- https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18472).
--
-- The storyboard also withholds issues by itsaplan label, and this store
-- holds no labels (20261119215000_storyboard_messages.sql). So this
-- migration hides what the store can name: rows of an INTSEC or HUB issue,
-- rows of a binding to those projects, and rows of the security agent's
-- namespace, factory-intsec, with every row that hangs from them (a run, an
-- attempt, a PR, a work item). Done + 7 days is not in this store either,
-- so every INTSEC row stays hidden. A later per-issue withheld flag (#9106)
-- extends factory_reader_embargoed only.
--
-- factory_reader reads only an explicit, reviewed allowlist:
-- factory_reader_relations names every relation and its rule (an embargo
-- row policy, reviewed as holding no sensitive data, or withheld).
-- factory_reader_provision(reader) makes the row policies, then grants
-- SELECT on exactly the allowed relations whose rule holds and
-- revokes every other table and column privilege, in one transaction. It
-- gives the login no default privilege, so a later table or view stays
-- unreadable until it is classified. It does nothing while the role does
-- not exist. The connector runs it in each migration's transaction
-- (migrations.applyOne) and after Apply and every 5 minutes
-- (migrations.GrantReaders), for a role that CloudNativePG makes later.
-- factory-observe refuses factory_sql while the login holds any privilege
-- outside the allowlist or on a relation another role owns
-- (observe.FactoryReaderReady). Other logins, such as the reaper's with
-- column grants, never evaluate these policies. The connector owns these
-- tables and skips row security.
--
-- A view reads its tables as the owner, past row security, so the login
-- reads no view.

-- This migration takes short table locks; it never queues behind a long read.
SET LOCAL lock_timeout = '10s';

CREATE FUNCTION public.factory_reader_embargoed(issue_key text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(upper(issue_key) ~ '^(INTSEC|HUB)-', false) $$;

CREATE FUNCTION public.factory_reader_embargoed_namespace(namespace text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(namespace = 'factory-intsec', false) $$;

-- Visibility of the delivery chain. factory_reader_work_item_visible(w) is
-- the one rule: the work item exists; its issue key, namespace and binding
-- are not embargoed (a missing binding is); every run of it carries its own
-- issue key; no attempt of those runs is in factory-intsec; and its turn
-- and synced attempts, when set, exist and belong to its own runs. So a run
-- that carries another issue's key hides its whole work item.
--
-- Row policies use exactly three predicates, as sets built from that rule
-- once per statement (a policy's `col IN (SELECT ...)` is hashed once, where
-- a per-row check took 35 s on 15k runs):
--   factory_reader_visible_work_items(): the work items the rule passes;
--   factory_reader_visible_runs(): the runs of those work items. A run
--     without a work item (a claim not yet dispatched, a reviewer run)
--     names its work only by an agent key: not visible;
--   factory_reader_visible_attempts(): the attempts of those runs.
-- Each set covers its own parent link (a work item its attempts, a run its
-- work item, an attempt its run). Every policy that follows a work item,
-- run or attempt column tests it against the matching set
-- (TestEveryLinkUsesTheVisibilityPredicate).
--
-- They read as the owner, past row security: the caller cannot see the
-- embargoed rows that decide them, and policies that read each other's
-- tables would recurse. A set can hold the ID of a row that the row's text
-- scan hides, so it tells a reader only that the ID passes the rule; the
-- scalar helpers return only a boolean. A reader learns at most whether an ID
-- or key is embargoed, which Joe accepted by design
-- (https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7353238372).
-- factory_reader_provision grants them to the reader only. Each lookup
-- uses an index: run (work_item_id), delivery_attempt (run_id, seq), and
-- upper(issue_key) on work_item and run.
CREATE FUNCTION public.factory_reader_work_item_visible(work_item bigint) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    RETURN coalesce((
        SELECT NOT (public.factory_reader_embargoed(w.issue_key)
            OR public.factory_reader_embargoed_namespace(w.kagent_namespace)
            OR b.name IS NULL
            OR coalesce(upper(b.itsaplan_project) IN ('INTSEC', 'HUB'), true)
            OR public.factory_reader_embargoed_namespace(b.kagent_namespace)
            OR EXISTS (SELECT 1 FROM public.run AS r LEFT JOIN public.delivery_attempt AS a ON a.run_id = r.id
                       WHERE r.work_item_id = w.id
                         AND (upper(r.issue_key) IS DISTINCT FROM upper(w.issue_key)
                              OR public.factory_reader_embargoed_namespace(a.kagent_namespace)))
            OR (w.turn_attempt_id IS NOT NULL
                AND NOT EXISTS (SELECT 1 FROM public.delivery_attempt AS a JOIN public.run AS r ON r.id = a.run_id
                                WHERE a.id = w.turn_attempt_id AND r.work_item_id = w.id))
            OR (w.synced_attempt_id IS NOT NULL
                AND NOT EXISTS (SELECT 1 FROM public.delivery_attempt AS a JOIN public.run AS r ON r.id = a.run_id
                                WHERE a.id = w.synced_attempt_id AND r.work_item_id = w.id)))
        FROM public.work_item AS w
        LEFT JOIN public.repo_binding AS b ON b.name = w.binding_name
        WHERE w.id = $1), false);
END
    $$;

CREATE FUNCTION public.factory_reader_visible_work_items() RETURNS SETOF bigint
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT w.id FROM public.work_item AS w WHERE public.factory_reader_work_item_visible(w.id) $$;

CREATE FUNCTION public.factory_reader_visible_runs() RETURNS SETOF bigint
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT r.id FROM public.run AS r
          WHERE r.work_item_id IN (SELECT public.factory_reader_visible_work_items()) $$;

CREATE FUNCTION public.factory_reader_visible_attempts() RETURNS SETOF bigint
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT a.id FROM public.delivery_attempt AS a
          WHERE a.run_id IN (SELECT public.factory_reader_visible_runs()) $$;


-- A Codex call's attempt, when the call's atespace and session are that
-- attempt's namespace and lowercased context ID; otherwise NULL. The
-- codex_call and codex_usage policies test it against the visible attempts,
-- so a usage row needs no nested row security.
CREATE FUNCTION public.factory_reader_call_attempt(call bigint) RETURNS bigint
    LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    RETURN (SELECT a.id FROM public.codex_call AS c JOIN public.delivery_attempt AS a ON a.id = c.delivery_attempt_id
            WHERE c.id = $1 AND a.kagent_namespace = c.atespace AND lower(a.context_id) = c.session_id
              AND NOT public.factory_reader_embargoed_namespace(c.atespace));
END
    $$;

-- An issue key is hidden when it is embargoed, when a work item that is not
-- visible carries it, or when a run carries it on a work item of another
-- key (which hides that work item). Triage, planner and decision rows name
-- issues by key only, so a HOME issue that the delivery chain hides (for
-- example, after an attempt ran in factory-intsec) stays hidden there too.
CREATE FUNCTION public.factory_reader_key_hidden(issue_key text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    RETURN public.factory_reader_embargoed($1)
        OR EXISTS (SELECT 1 FROM public.work_item AS w
                   WHERE upper(w.issue_key) = upper($1) AND NOT public.factory_reader_work_item_visible(w.id))
        OR EXISTS (SELECT 1 FROM public.run AS r JOIN public.work_item AS w ON w.id = r.work_item_id
                   WHERE upper(r.issue_key) = upper($1) AND upper(w.issue_key) <> upper($1));
END
    $$;

-- Short free text (titles, summaries, reasons, errors, decision text, JSON
-- arguments) is hidden when it names an INTSEC or HUB key, or any issue key
-- that factory_reader_key_hidden hides. NULL text hides nothing. Prompt
-- text is not scanned (the audit table in PR #9098 lists those columns).
CREATE FUNCTION public.factory_reader_text_hidden(body text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
BEGIN
    -- Most text names no key at all.
    IF $1 IS NULL OR $1 !~ '-[0-9]' THEN
        RETURN false;
    END IF;
    -- factory_reader_key_hidden for each key the text names, as one query:
    -- an embargoed key (factory_reader_embargoed, the one rule #9106
    -- extends), a key of a work item that is not visible, or a key a run
    -- carries on a work item of another key. A key starts after a
    -- non-alphanumeric character, so GITHUB-1 is no HUB key.
    RETURN EXISTS (
        SELECT 1 FROM regexp_matches(upper($1), '(^|[^A-Z0-9])([A-Z][A-Z0-9]*-[0-9]+)', 'g') AS m
        WHERE public.factory_reader_embargoed(m[2])
           OR EXISTS (SELECT 1 FROM public.work_item AS w
                      WHERE upper(w.issue_key) = m[2] AND NOT public.factory_reader_work_item_visible(w.id))
           OR EXISTS (SELECT 1 FROM public.run AS r JOIN public.work_item AS w ON w.id = r.work_item_id
                      WHERE upper(r.issue_key) = m[2] AND upper(w.issue_key) <> m[2]));
END
    $$;

REVOKE ALL ON FUNCTION public.factory_reader_work_item_visible(bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_visible_work_items() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_visible_runs() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_visible_attempts() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_call_attempt(bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_key_hidden(text) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.factory_reader_text_hidden(text) FROM PUBLIC;

-- The work-item check reads a work item's runs; the key check finds work
-- items and runs by key.
CREATE INDEX IF NOT EXISTS run_work_item_id ON public.run (work_item_id);
CREATE INDEX IF NOT EXISTS work_item_upper_issue_key ON public.work_item (upper(issue_key));
CREATE INDEX IF NOT EXISTS run_upper_issue_key ON public.run (upper(issue_key));

-- The reviewed allowlist (HOME-1163): every factory_connector relation, by
-- name, with the rule under which factory_reader reads it. The login reads
-- only the relations listed with a rule other than withheld, each once its
-- rule holds; it reads no other relation, a later one included.
-- TestEveryRelationIsClassified fails until each relation is listed here.
-- A relation stays readable only when its policy checks every column that
-- ties a row to an issue, a binding, a namespace, an agent, a run or an
-- attempt; otherwise it is withheld (the audit table is in PR #9098).
CREATE FUNCTION public.factory_reader_relations() RETURNS TABLE (relname name, rule text)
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
        ('triage_read', 'withheld'), ('fix_verdict', 'withheld'),
        -- GitHub facts and receipts, Renovate payloads: PR and repository
        -- data with no issue filter.
        ('github_fact', 'withheld'), ('github_receipt', 'withheld'), ('renovate_attempt', 'withheld'),
        ('github_consumer_checkpoint', 'withheld'),
        -- Escaped-defect scans (HOME-1520): commit subjects of main with no
        -- issue filter.
        ('escape_scan', 'withheld'), ('escaped_defect', 'withheld'),
        -- A grant block's scope names an agent namespace, and its reason
        -- is error text.
        ('grant_block', 'withheld'),
        -- Free planner text and errors.
        ('planner_run', 'withheld'), ('planner_tracker_attempt', 'withheld'), ('triage_run', 'withheld'),
        -- Send ledgers and writer leases.
        ('notify_attempt', 'withheld'), ('outbox_kind', 'withheld'), ('quota_read', 'withheld'),
        ('reaper_writer', 'withheld'), ('status_read', 'withheld'), ('stopped_pr_attempt', 'withheld'),
        ('writer', 'withheld'), ('schema_migrations', 'withheld')
    ) AS t (relname, rule)
    $$;

-- The reviewed row rules: one restrictive SELECT policy per embargo-policy
-- table. Each rule checks every column that ties its row to an issue, a
-- binding, a namespace, an agent, a run or an attempt; a column that
-- references a work item, run or attempt goes through the matching
-- visibility predicate. A positive EXISTS reads its parent under the
-- parent's own policy too.
CREATE FUNCTION public.factory_reader_rules() RETURNS TABLE (tbl name, visible text)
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
        ('joe_decision', 'NOT public.factory_reader_key_hidden(issue_key) AND NOT public.factory_reader_text_hidden(concat_ws('' '', new_value, old_value, joe_words, refusal, rationale))')
    ) AS t (tbl, visible)
    $$;

-- Whether a table has the reader's effective embargo policy: row security
-- on, and a policy named <reader>_embargo that is RESTRICTIVE, applies to
-- SELECT (or ALL), binds only the reader, and carries the comment that
-- factory_reader_provision wrote for the current reviewed rule and the qual
-- PostgreSQL stored. A policy with the right name and role that covers only
-- UPDATE, is permissive, or was altered fails. factory-observe calls it per
-- call (FactoryReaderReady); the provision replaces a policy that fails.
-- It guards against drift (a policy changed by a later migration or by
-- hand), not against the owner: factory_connector can rewrite a policy and
-- its comment together.
-- pg_get_expr names functions by search_path, so this function and
-- factory_reader_provision, which writes the comment, use the same one.
CREATE FUNCTION public.factory_reader_policy_effective(tbl regclass, reader name) RETURNS boolean
    LANGUAGE sql STABLE SET search_path = pg_catalog, public, pg_temp
    AS $$
    SELECT coalesce((SELECT c.relrowsecurity FROM pg_class AS c WHERE c.oid = $1), false)
       AND EXISTS (
        SELECT 1 FROM pg_policy AS p
        JOIN pg_class AS c ON c.oid = p.polrelid
        JOIN public.factory_reader_rules() AS r ON r.tbl = c.relname
        WHERE p.polrelid = $1 AND p.polname = $2 || '_embargo'
          AND NOT p.polpermissive AND p.polcmd IN ('r', '*')
          AND p.polroles = ARRAY[(SELECT oid FROM pg_roles WHERE rolname = $2)]
          AND obj_description(p.oid, 'pg_policy')
              = 'factory_reader rule ' || encode(sha256(convert_to(r.visible, 'UTF8')), 'hex')
                || ' qual ' || encode(sha256(convert_to(pg_get_expr(p.polqual, p.polrelid), 'UTF8')), 'hex'))
    $$;

CREATE FUNCTION public.factory_reader_provision(reader name) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    rule record;
    obj record;
    qual text;
    allowed boolean;
    made integer := 0;
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader) THEN
        RETURN 0;
    END IF;
    -- Short locks only. It runs in each migration's transaction, so a
    -- failure fails that migration; the 5-minute pass retries the rest.
    PERFORM set_config('lock_timeout', '5s', true);
    -- Policies first: a grant never exists without them. A policy that is
    -- not the effective one (factory_reader_policy_effective: wrong role,
    -- command, mode or rule) is made again.
    FOR rule IN SELECT * FROM public.factory_reader_rules()
    LOOP
        -- Some tables come from migrations that sort after this one.
        CONTINUE WHEN to_regclass('public.' || rule.tbl) IS NULL;
        -- Only the owner may secure a table. One owned by another role gets
        -- no policy here; the grants below withhold it, and factory-observe
        -- refuses calls while the login can read it (FactoryReaderReady).
        IF (SELECT relowner FROM pg_class WHERE oid = ('public.' || rule.tbl)::regclass) <> current_user::regrole THEN
            RAISE WARNING 'factory_reader: cannot secure table %, owned by another role; withheld', rule.tbl;
            CONTINUE;
        END IF;
        -- Row security, with a permissive policy that every other login
        -- matches.
        IF NOT (SELECT relrowsecurity FROM pg_class WHERE oid = ('public.' || rule.tbl)::regclass) THEN
            EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', rule.tbl);
            made := made + 1;
        END IF;
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public' AND tablename = rule.tbl
                       AND permissive = 'PERMISSIVE') THEN
            EXECUTE format('CREATE POLICY factory_reader_rows ON public.%I USING (true) WITH CHECK (true)', rule.tbl);
            made := made + 1;
        END IF;
        CONTINUE WHEN public.factory_reader_policy_effective(('public.' || rule.tbl)::regclass, reader);
        IF EXISTS (SELECT FROM pg_policy WHERE polrelid = ('public.' || rule.tbl)::regclass
                   AND polname = reader || '_embargo') THEN
            EXECUTE format('DROP POLICY %I ON public.%I', reader || '_embargo', rule.tbl);
        END IF;
        EXECUTE format('CREATE POLICY %I ON public.%I AS RESTRICTIVE FOR SELECT TO %I USING (%s)',
            reader || '_embargo', rule.tbl, reader, rule.visible);
        -- The comment records the SHA-256 of the reviewed rule and of the
        -- qual PostgreSQL stored for it, so a later ALTER POLICY is detected.
        SELECT pg_get_expr(p.polqual, p.polrelid) INTO qual FROM pg_policy AS p
        WHERE p.polrelid = ('public.' || rule.tbl)::regclass AND p.polname = reader || '_embargo';
        EXECUTE format('COMMENT ON POLICY %I ON public.%I IS %L', reader || '_embargo', rule.tbl,
            'factory_reader rule ' || encode(sha256(convert_to(rule.visible, 'UTF8')), 'hex')
            || ' qual ' || encode(sha256(convert_to(qual, 'UTF8')), 'hex'));
        made := made + 1;
    END LOOP;
    -- The embargo helpers, to the reader only.
    FOR obj IN SELECT unnest(ARRAY['public.factory_reader_visible_work_items()',
                                   'public.factory_reader_visible_runs()',
                                   'public.factory_reader_visible_attempts()',
                                   'public.factory_reader_call_attempt(bigint)',
                                   'public.factory_reader_key_hidden(text)',
                                   'public.factory_reader_text_hidden(text)']::regprocedure[]) AS fn
    LOOP
        IF NOT has_function_privilege(reader, obj.fn, 'EXECUTE') THEN
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', obj.fn, reader);
            made := made + 1;
        END IF;
    END LOOP;
    -- Then the grants, as grant_factory_sql_readers (HOME-1170) makes them:
    -- only a missing one, so a repeat call writes no catalog row.
    IF NOT has_schema_privilege(reader, 'public', 'USAGE') THEN
        EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', reader);
        made := made + 1;
    END IF;
    -- Exactly the allowlist: SELECT on each public relation that
    -- factory_reader_relations lists with a rule other than withheld, once
    -- its rule holds (the embargo policy exists), and
    -- no privilege at all, table or column, on any other relation in any
    -- non-system schema. A table or view a later migration adds is
    -- unlisted, so it stays unreadable until someone classifies it
    -- (TestEveryRelationIsClassified).
    FOR obj IN SELECT c.oid, n.nspname, c.relname, c.relkind, c.relowner = current_user::regrole AS owned, l.rule
               FROM pg_class c
               JOIN pg_namespace n ON n.oid = c.relnamespace
               LEFT JOIN public.factory_reader_relations() AS l
                 ON n.nspname = 'public' AND l.relname = c.relname
               WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
                 AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
                 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
    LOOP
        -- A relation of another role: never granted. A privilege its owner
        -- granted cannot be revoked here; factory-observe then refuses calls.
        IF NOT obj.owned THEN
            IF has_any_column_privilege(reader, obj.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
               OR has_table_privilege(reader, obj.oid, 'DELETE, TRUNCATE, TRIGGER') THEN
                BEGIN
                    EXECUTE format('REVOKE ALL ON %I.%I FROM %I', obj.nspname, obj.relname, reader);
                EXCEPTION WHEN insufficient_privilege THEN
                    NULL;
                END;
                RAISE WARNING 'factory_reader: cannot secure %.%, owned by another role; withheld where the grant allows', obj.nspname, obj.relname;
            END IF;
            CONTINUE;
        END IF;
        allowed := CASE obj.rule
            WHEN 'embargo policy' THEN public.factory_reader_policy_effective(obj.oid, reader)
            WHEN 'reviewed: no sensitive data' THEN true
            ELSE false
        END;
        IF allowed THEN
            -- SELECT only; never another privilege.
            IF has_table_privilege(reader, obj.oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
               OR has_any_column_privilege(reader, obj.oid, 'INSERT, UPDATE, REFERENCES') THEN
                EXECUTE format('REVOKE ALL ON %I.%I FROM %I', obj.nspname, obj.relname, reader);
                made := made + 1;
            END IF;
            IF NOT has_table_privilege(reader, obj.oid, 'SELECT') THEN
                EXECUTE format('GRANT SELECT ON %I.%I TO %I', obj.nspname, obj.relname, reader);
                made := made + 1;
            END IF;
        ELSIF has_any_column_privilege(reader, obj.oid, 'SELECT, INSERT, UPDATE, REFERENCES')
              OR has_table_privilege(reader, obj.oid, 'DELETE, TRUNCATE, TRIGGER') THEN
            -- A table-level REVOKE ALL also clears column grants.
            EXECUTE format('REVOKE ALL ON %I.%I FROM %I', obj.nspname, obj.relname, reader);
            made := made + 1;
        END IF;
    END LOOP;
    -- No default privilege for the login, in any schema or globally: a
    -- later table gets no grant.
    FOR obj IN SELECT DISTINCT n.nspname FROM pg_default_acl d
               LEFT JOIN pg_namespace n ON n.oid = d.defaclnamespace
               WHERE d.defaclrole = current_user::text::regrole AND d.defaclobjtype = 'r'
                 AND EXISTS (SELECT FROM aclexplode(d.defaclacl) a WHERE a.grantee = reader::text::regrole)
    LOOP
        IF obj.nspname IS NULL THEN
            EXECUTE format('ALTER DEFAULT PRIVILEGES REVOKE ALL ON TABLES FROM %I', reader);
        ELSE
            EXECUTE format('ALTER DEFAULT PRIVILEGES IN SCHEMA %I REVOKE ALL ON TABLES FROM %I', obj.nspname, reader);
        END IF;
        made := made + 1;
    END LOOP;
    RETURN made;
END
$fn$;

-- Drops the reader's embargo policies, so a migration may drop or retype a
-- column that a rule names: a policy depends on each column its expression
-- uses. migrations.applyOne calls it in each migration's transaction before
-- the migration's SQL, and factory_reader_provision makes the policies again
-- after it, before commit. No other session sees the table without its
-- policy, because the change commits only with the new policy. A rule that
-- still names a dropped column fails the provision, and so the migration.
CREATE FUNCTION public.factory_reader_drop_policies(reader name) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    p record;
    dropped integer := 0;
BEGIN
    PERFORM set_config('lock_timeout', '5s', true);
    FOR p IN SELECT pol.polname, c.relname FROM pg_policy AS pol
             JOIN pg_class AS c ON c.oid = pol.polrelid
             WHERE c.relnamespace = 'public'::regnamespace AND c.relowner = current_user::regrole
               AND pol.polname = reader || '_embargo'
    LOOP
        EXECUTE format('DROP POLICY %I ON public.%I', p.polname, p.relname);
        dropped := dropped + 1;
    END LOOP;
    RETURN dropped;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_drop_policies(name) FROM PUBLIC;

-- Only the owner runs it, as the connector does (migrations.GrantReaders).
REVOKE ALL ON FUNCTION public.factory_reader_provision(name) FROM PUBLIC;
