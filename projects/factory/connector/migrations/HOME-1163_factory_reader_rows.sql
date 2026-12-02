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
-- row policy, a filtering view, reviewed as holding no sensitive data, or
-- withheld). factory_reader_provision(reader) makes the row policies, then
-- grants SELECT on exactly the allowed relations whose rule holds and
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
-- A view reads its tables as the owner, past row security, so a view that
-- can show an embargoed row filters it itself, as a security_barrier view
-- so that no caller predicate runs first.

-- This migration takes short table locks; it never queues behind a long read.
SET LOCAL lock_timeout = '10s';

CREATE FUNCTION public.factory_reader_embargoed(issue_key text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(upper(issue_key) ~ '^(INTSEC|HUB)-', false) $$;

CREATE FUNCTION public.factory_reader_embargoed_namespace(namespace text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(namespace = 'factory-intsec', false) $$;

-- A binding to an embargoed project or namespace. It reads as the owner,
-- past row security, because the caller cannot see an embargoed binding.
-- Views, which run as the owner, join repo_binding themselves instead.
-- Every helper here returns only a boolean, never row content; a reader
-- that may execute this one learns only whether a binding name is
-- embargoed, which Joe accepted by design
-- (https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7353238372).
CREATE FUNCTION public.factory_reader_embargoed_binding(binding text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$
    SELECT EXISTS (
        SELECT 1 FROM public.repo_binding AS b
        WHERE b.name = $1
          AND (upper(b.itsaplan_project) IN ('INTSEC', 'HUB')
               OR public.factory_reader_embargoed_namespace(b.kagent_namespace)))
    $$;
-- Only the embargoed logins call it; factory_reader_provision grants it.
REVOKE ALL ON FUNCTION public.factory_reader_embargoed_binding(text) FROM PUBLIC;


-- Whether the session's login reads under the embargo: it has the embargo
-- policy that factory_reader_provision makes.
CREATE FUNCTION public.factory_reader_embargo_applies() RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
    SELECT EXISTS (
        SELECT 1 FROM pg_catalog.pg_policies
        WHERE schemaname = 'public' AND tablename = 'work_item'
          AND policyname = session_user || '_embargo' AND session_user = ANY (roles))
    $$;

-- Whether an owner-run view filters for the embargo: a security_barrier
-- view that calls factory_reader_embargo_applies.
CREATE FUNCTION public.factory_reader_view_filters(view regclass) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT coalesce('security_barrier=true' = ANY (c.reloptions), false)
       AND position('factory_reader_embargo_applies()' IN pg_get_viewdef(c.oid)) > 0
    FROM pg_catalog.pg_class AS c WHERE c.oid = view
    $$;

-- Wraps an owner-run view's current definition in the same columns and the
-- embargo filter, as a security_barrier view, unless it filters already.
-- It returns whether it changed the view.
CREATE FUNCTION public.factory_reader_wrap_view(view text, visible text) RETURNS boolean
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
BEGIN
    IF to_regclass('public.' || view) IS NULL
       OR public.factory_reader_view_filters(('public.' || view)::regclass) THEN
        RETURN false;
    END IF;
    -- Only the owner may replace it. The provision withholds a view it
    -- cannot filter.
    IF (SELECT relowner FROM pg_class WHERE oid = ('public.' || view)::regclass) <> current_user::regrole THEN
        RAISE WARNING 'factory_reader: cannot filter view %, owned by another role; withheld', view;
        RETURN false;
    END IF;
    EXECUTE format('CREATE OR REPLACE VIEW public.%I WITH (security_barrier = true) AS '
        'SELECT v.* FROM (%s) AS v WHERE NOT (SELECT public.factory_reader_embargo_applies()) OR (%s)',
        view, rtrim(pg_get_viewdef(('public.' || view)::regclass), E'; \n'), visible);
    RETURN true;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_wrap_view(text, text) FROM PUBLIC;

-- The reviewed allowlist (HOME-1163): every factory_connector relation, by
-- name, with the rule under which factory_reader reads it. The login reads
-- only the relations listed with a rule other than withheld, each once its
-- rule holds; it reads no other relation, a later one included.
-- TestEveryRelationIsClassified fails until each relation is listed here.
CREATE FUNCTION public.factory_reader_relations() RETURNS TABLE (relname name, rule text)
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $$
    SELECT relname::name, rule FROM (VALUES
        -- Embargo row policy (factory_reader_provision makes it).
        ('activation_followup', 'embargo policy'), ('admission_read', 'embargo policy'),
        ('alert_ticket', 'embargo policy'), ('assessment', 'embargo policy'),
        ('bosun_request', 'embargo policy'), ('cancellation', 'embargo policy'),
        ('codex_call', 'embargo policy'), ('codex_usage', 'embargo policy'),
        ('deferred_fence', 'embargo policy'), ('delivery_attempt', 'embargo policy'),
        ('delivery_outcome', 'embargo policy'), ('delivery_read', 'embargo policy'),
        ('human_gate_attempt', 'embargo policy'), ('human_gate_issue', 'embargo policy'),
        ('joe_decision', 'embargo policy'), ('merge_lesson', 'embargo policy'),
        ('outbox', 'embargo policy'), ('pending_merge_review', 'embargo policy'),
        ('planner_proposal', 'embargo policy'), ('pull_request', 'embargo policy'),
        ('recovery_hold', 'embargo policy'), ('renovate_major', 'embargo policy'),
        ('repo_binding', 'embargo policy'), ('review_event', 'embargo policy'),
        ('review_verdict', 'embargo policy'), ('run', 'embargo policy'),
        ('scoped_worker_fence', 'embargo policy'), ('session_deletion', 'embargo policy'),
        ('storyboard_approved_message', 'embargo policy'), ('task_metadata_read', 'embargo policy'),
        ('task_transcript', 'embargo policy'), ('triage_action', 'embargo policy'),
        ('triage_digest', 'embargo policy'), ('triage_index', 'embargo policy'),
        ('triage_read', 'embargo policy'), ('unassigned_worker_loss', 'embargo policy'),
        ('work_item', 'embargo policy'), ('worker_deletion', 'embargo policy'),
        ('worker_fence', 'embargo policy'), ('worker_pool_capacity', 'embargo policy'),
        -- security_barrier views that filter for the embargo.
        ('accepted_actor_call', 'filtered view'), ('bosun_request_status', 'filtered view'),
        ('pr_delivery_results', 'filtered view'), ('storyboard_delivery', 'filtered view'),
        ('triage_override', 'filtered view'),
        -- Reviewed: schedule config from the chart, and counts and rates
        -- over the filtered pr_delivery_results.
        ('planner_schedule', 'reviewed: no sensitive data'),
        ('arm_delivery_results', 'reviewed: no sensitive data'),
        -- Withheld. GitHub facts and receipts, Renovate payloads: PR and
        -- repository data with no issue filter.
        ('github_fact', 'withheld'), ('github_receipt', 'withheld'), ('renovate_attempt', 'withheld'),
        -- A grant block's scope names an agent namespace, and its reason
        -- is error text.
        ('grant_block', 'withheld'),
        -- Free planner text and errors.
        ('planner_run', 'withheld'), ('planner_tracker_attempt', 'withheld'), ('triage_run', 'withheld'),
        -- Approved storyboard messages of any project, joined past their
        -- work item's and attempt's embargo; no agent needs them.
        ('storyboard_task_messages', 'withheld'), ('storyboard_tasks', 'withheld'),
        -- HOME storyboard views, until #9106 filters them.
        ('storyboard_messages', 'withheld'), ('storyboard_prose_messages', 'withheld'),
        ('storyboard_pull_requests', 'withheld'), ('storyboard_reviews', 'withheld'),
        -- Send ledgers and writer leases: no use to an agent.
        ('notify_attempt', 'withheld'), ('outbox_kind', 'withheld'), ('quota_read', 'withheld'),
        ('reaper_writer', 'withheld'), ('status_read', 'withheld'), ('stopped_pr_attempt', 'withheld'),
        ('writer', 'withheld'), ('schema_migrations', 'withheld')
    ) AS t (relname, rule)
    $$;

CREATE FUNCTION public.factory_reader_provision(reader name) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    rule record;
    obj record;
    bound name[];
    allowed boolean;
    made integer := 0;
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader) THEN
        RETURN 0;
    END IF;
    -- Short locks only. It runs in each migration's transaction, so a
    -- failure fails that migration; the 5-minute pass retries the rest.
    PERFORM set_config('lock_timeout', '5s', true);
    -- Policies first: a grant never exists without them. A policy of this
    -- name that binds another role (a renamed login) is made again. A row
    -- that hangs from a parent is visible only with its parent, whose own
    -- policy applies inside the subquery.
    FOR rule IN SELECT * FROM (VALUES
        -- Rows that name their issue, binding or namespace.
        ('work_item', 'NOT public.factory_reader_embargoed(issue_key) AND NOT public.factory_reader_embargoed_namespace(kagent_namespace) AND NOT public.factory_reader_embargoed_binding(binding_name)'),
        ('run', 'NOT public.factory_reader_embargoed(issue_key) AND (work_item_id IS NULL OR EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id))'),
        ('triage_index', 'NOT public.factory_reader_embargoed(issue_key)'),
        ('triage_action', 'NOT public.factory_reader_embargoed(target)'),
        ('triage_read', 'NOT public.factory_reader_embargoed(target)'),
        ('planner_proposal', 'NOT public.factory_reader_embargoed(issue_key)'),
        ('joe_decision', 'NOT public.factory_reader_embargoed(issue_key)'),
        ('activation_followup', 'NOT public.factory_reader_embargoed(issue_key) AND EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('storyboard_approved_message', 'NOT public.factory_reader_embargoed(issue_key) AND upper(itsaplan_project) NOT IN (''INTSEC'', ''HUB'')'),
        ('renovate_major', 'NOT public.factory_reader_embargoed(issue_key)'),
        -- A request before it is filed has no issue yet: withheld until its
        -- key is known and not embargoed.
        ('bosun_request', 'issue_key IS NOT NULL AND NOT public.factory_reader_embargoed(issue_key)'),
        ('pending_merge_review', 'NOT public.factory_reader_embargoed_binding(binding_name)'),
        ('repo_binding', 'upper(itsaplan_project) NOT IN (''INTSEC'', ''HUB'') AND NOT public.factory_reader_embargoed_namespace(kagent_namespace)'),
        ('worker_deletion', 'NOT public.factory_reader_embargoed_namespace(namespace)'),
        ('alert_ticket', 'NOT public.factory_reader_embargoed(issue_key) AND NOT public.factory_reader_embargoed_namespace(labels ->> ''namespace'')'),
        ('worker_pool_capacity', 'NOT public.factory_reader_embargoed_namespace(namespace)'),
        -- Rows that name only an issue ID: shown only when the login can see
        -- a work item or triage row of that issue, under their own policies.
        -- A deferred start's fence comes before either exists: withheld.
        ('deferred_fence', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.issue_id = deferred_fence.issue_id) OR EXISTS (SELECT 1 FROM public.triage_index AS t WHERE t.issue_id = deferred_fence.issue_id)'),
        ('triage_digest', 'triage_digest.issue_id IS NULL OR EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.issue_id = triage_digest.issue_id) OR EXISTS (SELECT 1 FROM public.triage_index AS t WHERE t.issue_id = triage_digest.issue_id)'),
        -- Rows of a run.
        ('task_transcript', 'EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = run_id)'),
        -- A row with no run, such as a deferred start, carries its issue in
        -- a payload whose shape depends on its kind: withheld.
        ('outbox', 'EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = run_id)'),
        ('admission_read', 'EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = run_id)'),
        ('cancellation', 'EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = run_id) AND EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = delivery_attempt_id)'),
        ('delivery_attempt', 'EXISTS (SELECT 1 FROM public.run AS r WHERE r.id = run_id) AND NOT public.factory_reader_embargoed_namespace(kagent_namespace)'),
        -- Rows of a delivery attempt or a Codex call.
        ('task_metadata_read', 'EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = attempt_id)'),
        ('unassigned_worker_loss', 'EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = attempt_id)'),
        ('worker_fence', 'EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = attempt_id) AND NOT public.factory_reader_embargoed_namespace(namespace)'),
        ('scoped_worker_fence', 'EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = attempt_id) AND NOT public.factory_reader_embargoed_namespace(namespace)'),
        ('codex_call', 'NOT public.factory_reader_embargoed_namespace(atespace) AND (delivery_attempt_id IS NULL OR EXISTS (SELECT 1 FROM public.delivery_attempt AS a WHERE a.id = delivery_attempt_id))'),
        ('codex_usage', 'EXISTS (SELECT 1 FROM public.codex_call AS c WHERE c.id = call_id)'),
        -- Rows of a work item.
        ('pull_request', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('delivery_outcome', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('merge_lesson', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('recovery_hold', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('session_deletion', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_item_id)'),
        ('assessment', 'EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.id = work_id)'),
        -- Rows of a pull request.
        ('review_verdict', 'EXISTS (SELECT 1 FROM public.pull_request AS p WHERE p.id = pull_request_id)'),
        ('review_event', 'EXISTS (SELECT 1 FROM public.pull_request AS p WHERE p.id = pull_request_id)'),
        ('delivery_read', 'EXISTS (SELECT 1 FROM public.pull_request AS p WHERE p.id = pull_request_id)'),
        ('human_gate_issue', 'EXISTS (SELECT 1 FROM public.pull_request AS p WHERE p.id = human_gate_issue.pull_request_id) AND (human_gate_issue.issue_id IS NULL OR EXISTS (SELECT 1 FROM public.work_item AS w WHERE w.issue_id = human_gate_issue.issue_id) OR EXISTS (SELECT 1 FROM public.triage_index AS t WHERE t.issue_id = human_gate_issue.issue_id))'),
        ('human_gate_attempt', 'EXISTS (SELECT 1 FROM public.human_gate_issue AS g WHERE g.id = gate_id)')
    ) AS t (tbl, visible)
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
        SELECT p.roles INTO bound FROM pg_policies AS p
        WHERE p.schemaname = 'public' AND p.tablename = rule.tbl
          AND p.policyname = reader || '_embargo';
        CONTINUE WHEN FOUND AND reader = ANY (bound);
        IF FOUND THEN
            EXECUTE format('DROP POLICY %I ON public.%I', reader || '_embargo', rule.tbl);
        END IF;
        EXECUTE format('CREATE POLICY %I ON public.%I AS RESTRICTIVE FOR SELECT TO %I USING (%s)',
            reader || '_embargo', rule.tbl, reader, rule.visible);
        made := made + 1;
    END LOOP;
    -- Owner-run views from migrations that sort after this one:
    -- accepted_actor_call (HOME-403) and bosun_request_status (HOME-1170).
    -- This runs in each later migration's transaction, so a migration that
    -- replaces one of them commits it filtered.
    FOR rule IN SELECT * FROM (VALUES
        -- The view runs as the owner, so its subquery sees every row.
        ('accepted_actor_call', 'NOT public.factory_reader_embargoed_namespace(v.kagent_namespace) AND NOT EXISTS (
            SELECT 1 FROM public.delivery_attempt AS a
            JOIN public.run AS r ON r.id = a.run_id
            LEFT JOIN public.work_item AS w ON w.id = r.work_item_id
            LEFT JOIN public.repo_binding AS b ON b.name = w.binding_name
            WHERE a.id = v.id
              AND (public.factory_reader_embargoed(r.issue_key) OR public.factory_reader_embargoed(w.issue_key)
                   OR public.factory_reader_embargoed_namespace(w.kagent_namespace)
                   OR upper(b.itsaplan_project) IN (''INTSEC'', ''HUB'')
                   OR public.factory_reader_embargoed_namespace(b.kagent_namespace)))'),
        ('bosun_request_status', 'v.issue_key IS NOT NULL AND NOT public.factory_reader_embargoed(v.issue_key)')
    ) AS t (tbl, visible)
    LOOP
        IF public.factory_reader_wrap_view(rule.tbl, rule.visible) THEN
            made := made + 1;
        END IF;
    END LOOP;
    IF NOT has_function_privilege(reader, 'public.factory_reader_embargoed_binding(text)', 'EXECUTE') THEN
        EXECUTE format('GRANT EXECUTE ON FUNCTION public.factory_reader_embargoed_binding(text) TO %I', reader);
        made := made + 1;
    END IF;
    -- Then the grants, as grant_factory_sql_readers (HOME-1170) makes them:
    -- only a missing one, so a repeat call writes no catalog row.
    IF NOT has_schema_privilege(reader, 'public', 'USAGE') THEN
        EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', reader);
        made := made + 1;
    END IF;
    -- Exactly the allowlist: SELECT on each public relation that
    -- factory_reader_relations lists with a rule other than withheld, once
    -- its rule holds (the embargo policy exists, or the view filters), and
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
            WHEN 'embargo policy' THEN EXISTS (SELECT FROM pg_policies p WHERE p.schemaname = 'public'
                AND p.tablename = obj.relname AND p.policyname = reader || '_embargo' AND reader = ANY (p.roles))
            WHEN 'filtered view' THEN obj.relkind IN ('v', 'm') AND public.factory_reader_view_filters(obj.oid)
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

-- Only the owner runs it, as the connector does (migrations.GrantReaders).
REVOKE ALL ON FUNCTION public.factory_reader_provision(name) FROM PUBLIC;

-- Views that can show an embargoed row to an embargoed login. Of the other
-- owner-run views, the login reads only arm_delivery_results (aggregates of
-- pr_delivery_results); the rest stay closed to it, the HOME storyboard
-- views until #9106 filters them. factory_reader_provision wraps the two
-- that come from later migrations (factory_reader_relations lists them).
CREATE OR REPLACE VIEW public.storyboard_delivery WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, item.issue_key, item.session_id,
       item.state, item.review_rounds, pr.number AS pr_number, pr.merged_at
FROM public.work_item AS item
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
LEFT JOIN public.pull_request AS pr ON pr.work_item_id = item.id
WHERE NOT (SELECT public.factory_reader_embargo_applies())
   OR NOT (public.factory_reader_embargoed(item.issue_key)
           OR public.factory_reader_embargoed_namespace(item.kagent_namespace)
           OR upper(binding.itsaplan_project) IN ('INTSEC', 'HUB')
           OR public.factory_reader_embargoed_namespace(binding.kagent_namespace));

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
    SELECT x.id, x.new_value FROM public.joe_decision AS x
    WHERE x.issue_key = a.target AND x.state = 'done' AND x.id > a.overrides
      AND x.created_at > a.applied_at
      AND x.field = CASE a.op WHEN 'set_priority' THEN 'priority' ELSE 'rank' END
    ORDER BY x.id LIMIT 1
) AS n ON true
WHERE a.result = 'done' AND a.applied_at IS NOT NULL
  AND (NOT (SELECT public.factory_reader_embargo_applies()) OR NOT public.factory_reader_embargoed(a.target));

CREATE OR REPLACE VIEW public.pr_delivery_results WITH (security_barrier = true) AS
SELECT o.node_id, o.work_item_id, o.number, o.arm, o.task_class, o.guidance_version,
       o.first_build_minutes, o.rework_minutes, o.review_rounds, o.ci_fix_rounds, o.tokens,
       o.time_held, o.merged_at, o.merge_sha, o.abandoned, o.reverted_at, o.checked_until,
       o.metrics_recorded, o.retry_at, o.scan_until,
       o.merged_at IS NOT NULL AS merged, o.reverted_at IS NOT NULL AS reverted
FROM public.delivery_outcome AS o
WHERE NOT (SELECT public.factory_reader_embargo_applies())
   OR EXISTS (SELECT 1 FROM public.work_item AS w
              JOIN public.repo_binding AS b ON b.name = w.binding_name
              WHERE w.id = o.work_item_id
                AND NOT public.factory_reader_embargoed(w.issue_key)
                AND NOT public.factory_reader_embargoed_namespace(w.kagent_namespace)
                AND upper(b.itsaplan_project) NOT IN ('INTSEC', 'HUB')
                AND NOT public.factory_reader_embargoed_namespace(b.kagent_namespace));
