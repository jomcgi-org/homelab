CREATE TABLE coder_pool_history (
    effective_at timestamptz PRIMARY KEY DEFAULT clock_timestamp(),
    pools jsonb NOT NULL
);

CREATE TABLE admission_hold_interval (
    run_id bigint NOT NULL,
    agent_key text NOT NULL,
    reason text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE UNIQUE INDEX admission_hold_open ON admission_hold_interval(run_id) WHERE ended_at IS NULL;
LOCK TABLE run IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO public.admission_hold_interval(run_id, agent_key, reason, started_at)
SELECT id, agent_key, hold_reason, now() FROM run WHERE hold_reason <> '' AND state IN ('waiting','claimed');

CREATE FUNCTION track_admission_hold() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changed_at timestamptz := clock_timestamp();
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.agent_key = NEW.agent_key
       AND OLD.hold_reason = NEW.hold_reason
       AND (OLD.state IN ('waiting','claimed')) = (NEW.state IN ('waiting','claimed')) THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'INSERT' AND OLD.hold_reason <> '' THEN
        UPDATE public.admission_hold_interval SET ended_at = changed_at
        WHERE run_id = OLD.id AND ended_at IS NULL;
    END IF;
    IF TG_OP <> 'DELETE' AND NEW.hold_reason <> '' AND NEW.state IN ('waiting','claimed') THEN
        INSERT INTO public.admission_hold_interval VALUES (NEW.id, NEW.agent_key, NEW.hold_reason, changed_at, NULL);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER admission_hold_changed AFTER INSERT OR UPDATE OF hold_reason, state, agent_key OR DELETE ON run
FOR EACH ROW EXECUTE FUNCTION track_admission_hold();

-- Preserve historical occupancy even if the run is later deleted.
CREATE TABLE coder_slot_interval (
    run_id bigint NOT NULL,
    agent_key text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE UNIQUE INDEX coder_slot_open ON coder_slot_interval(run_id) WHERE ended_at IS NULL;

-- Match CountBusyRuns in connector/store/store.go.
CREATE FUNCTION public.owns_coder_slot(text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT $1 NOT IN ('closed', 'stale', 'waiting')
$$;
INSERT INTO public.coder_slot_interval(run_id, agent_key, started_at)
SELECT id, agent_key, now() FROM run WHERE public.owns_coder_slot(state);

CREATE FUNCTION track_coder_slot() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changed_at timestamptz := clock_timestamp();
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.agent_key = NEW.agent_key
       AND public.owns_coder_slot(OLD.state) = public.owns_coder_slot(NEW.state) THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'INSERT' AND public.owns_coder_slot(OLD.state) THEN
        UPDATE public.coder_slot_interval SET ended_at = changed_at
        WHERE run_id = OLD.id AND ended_at IS NULL;
    END IF;
    IF TG_OP <> 'DELETE' AND public.owns_coder_slot(NEW.state) THEN
        INSERT INTO public.coder_slot_interval VALUES (NEW.id, NEW.agent_key, changed_at, NULL);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER coder_slot_changed AFTER INSERT OR UPDATE OF state, agent_key OR DELETE ON run
FOR EACH ROW EXECUTE FUNCTION track_coder_slot();

-- Keep run-linked history and effective pool membership private.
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
        ('admission_hold_interval', 'withheld'), ('coder_slot_interval', 'withheld'),
        ('coder_pool_history', 'withheld'),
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
