-- Pending planner runs claimed from itsaplan while waiting for the planner
-- slot (HOME-1880). At most one active run per schedule is kept; older
-- pending runs are marked skipped and reported back to itsaplan.
CREATE TABLE planner_pending (
    itsaplan_run_id bigint PRIMARY KEY,
    schedule text NOT NULL REFERENCES planner_schedule (name),
    itsaplan_attempt integer NOT NULL DEFAULT 1,
    trigger text NOT NULL DEFAULT 'schedule',
    queued_at timestamptz NOT NULL DEFAULT now(),
    heartbeat_at timestamptz NOT NULL DEFAULT now(),
    skipped_at timestamptz,
    superseded_by bigint,
    report_attempts integer NOT NULL DEFAULT 0,
    report_after timestamptz,
    CHECK ((skipped_at IS NULL) = (superseded_by IS NULL))
);
CREATE INDEX planner_pending_schedule ON planner_pending (schedule, itsaplan_run_id)
    WHERE skipped_at IS NULL;
CREATE INDEX planner_pending_skipped ON planner_pending (report_after, itsaplan_run_id)
    WHERE skipped_at IS NOT NULL;

-- Migrations.Versions orders this file after HOME-567, whose copy of this
-- list it extends.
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
        ('triage_card', 'withheld'), ('triage_report', 'withheld'),
        -- GitHub facts and receipts, Renovate payloads: PR and repository
        -- data with no issue filter.
        ('github_fact', 'withheld'), ('github_receipt', 'withheld'), ('renovate_attempt', 'withheld'),
        ('github_consumer_checkpoint', 'withheld'),
        -- Session merge healer state (HOME-1572): PR numbers, issue keys and error text.
        ('session_merge', 'withheld'), ('session_merge_scan', 'withheld'),
        -- CI results by PR head (HOME-1519): no issue filter.
        ('ci_head', 'withheld'),
        -- A grant block's scope names an agent namespace, and its reason
        -- is error text.
        ('grant_block', 'withheld'),
        -- Escaped-defect scan (HOME-1520): commit SHAs, PR numbers and
        -- fix text with no issue filter.
        ('escape_scan', 'withheld'), ('escaped_defect', 'withheld'),
        -- Free planner text and errors.
        ('planner_pending', 'withheld'), ('planner_run', 'withheld'),
        ('planner_tracker_attempt', 'withheld'), ('triage_run', 'withheld'),
        -- Arbiter rulings on coder holds: model reasons and work item IDs
        -- with no issue filter.
        ('hold_ruling', 'withheld'),
        -- Send ledgers and writer leases.
        ('notify_attempt', 'withheld'), ('outbox_kind', 'withheld'), ('quota_read', 'withheld'),
        ('reaper_writer', 'withheld'), ('status_read', 'withheld'), ('stopped_pr_attempt', 'withheld'),
        ('writer', 'withheld'), ('schema_migrations', 'withheld')
    ) AS t (relname, rule)
    $$;
