-- HOME-1572: the connector closes the HOME issues that a merged session PR
-- names in a `Closes HOME-N` line (dispatch/session_merge.go).

-- One row per merged PR and issue key, and one row with an empty key for
-- each scanned PR, so the scan reads a PR's commits once.
CREATE TABLE session_merge (
    binding_name text NOT NULL REFERENCES repo_binding (name),
    number integer NOT NULL,
    issue_key text NOT NULL,
    pr_url text NOT NULL,
    merge_sha text NOT NULL DEFAULT '',
    activation text NOT NULL DEFAULT 'none',
    outcome text NOT NULL DEFAULT 'pending'
        CHECK (outcome IN ('scanned', 'pending', 'done', 'followup', 'skipped', 'error')),
    reason text,
    followup_id bigint,
    followup_key text,
    -- Set before the Done move. A retry that finds it set and the issue open
    -- writes nothing: a person reopened the issue after the move.
    move_started_at timestamptz,
    seen_at timestamptz NOT NULL,
    settled_at timestamptz,
    PRIMARY KEY (binding_name, number, issue_key)
);
CREATE INDEX session_merge_open ON session_merge (outcome) WHERE outcome IN ('pending', 'error', 'followup');

-- The scan's checkpoint per binding: merges at or after it are listed again.
CREATE TABLE session_merge_scan (
    binding_name text PRIMARY KEY REFERENCES repo_binding (name),
    since timestamptz NOT NULL
);

INSERT INTO outbox_kind (kind) VALUES ('session_merge');

-- HOME-527 sorts after this file, so its copy of this list also names the
-- new tables. A database that applied HOME-527 first gets this copy.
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
