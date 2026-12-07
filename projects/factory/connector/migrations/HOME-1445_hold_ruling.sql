-- Arbiter first on coder holds (projects/factory/ARCHITECTURE.md): one
-- ruling per coder hold whose round pushed nothing. The row is the audit
-- record; the issue comment repeats it for people (dispatch/hold_arbiter.go).
CREATE TABLE hold_ruling (
    work_item_id bigint NOT NULL REFERENCES work_item (id),
    -- The hold this rules on: work_item.coder_hold_at when it was held.
    hold_at timestamptz NOT NULL,
    blocked_class text NOT NULL,
    pr_number integer,
    head_sha text NOT NULL DEFAULT '',
    -- The goal criteria the reviewer reported open at head_sha: the only
    -- criteria a relax may move.
    relaxable integer[] NOT NULL DEFAULT '{}',
    -- sha256 of the issue description those criteria are numbered in. A
    -- relax marker carries it; a changed description escalates.
    issue_digest text NOT NULL DEFAULT '',
    message_id text NOT NULL,
    task_id text,
    session_id text,
    sends integer NOT NULL DEFAULT 0,
    started_at timestamptz NOT NULL,
    decided_at timestamptz,
    -- abandoned: Joe released the hold while the ruling was pending.
    decision text CHECK (decision IN ('relax', 'narrow', 'escalate', 'abandoned')),
    -- arbiter, a hard limit, unavailable:<why> or invalid:<why>.
    cause text,
    moves jsonb,
    instruction text,
    reason text,
    PRIMARY KEY (work_item_id, hold_at),
    CHECK ((decided_at IS NULL) = (decision IS NULL))
);
CREATE INDEX hold_ruling_pending ON hold_ruling (work_item_id) WHERE decided_at IS NULL;

-- Migrations.Versions orders this file after HOME-527, whose copy of this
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
        ('planner_run', 'withheld'), ('planner_tracker_attempt', 'withheld'), ('triage_run', 'withheld'),
        -- Arbiter rulings on coder holds: model reasons and work item IDs
        -- with no issue filter.
        ('hold_ruling', 'withheld'),
        -- Send ledgers and writer leases.
        ('notify_attempt', 'withheld'), ('outbox_kind', 'withheld'), ('quota_read', 'withheld'),
        ('reaper_writer', 'withheld'), ('status_read', 'withheld'), ('stopped_pr_attempt', 'withheld'),
        ('writer', 'withheld'), ('schema_migrations', 'withheld')
    ) AS t (relname, rule)
    $$;
