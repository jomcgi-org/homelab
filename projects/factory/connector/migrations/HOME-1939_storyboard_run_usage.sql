-- HOME-1939: per-run token usage for non-withheld HOME issues in the public
-- storyboard. Exposes sanitized counts, model/arm metadata and timestamps
-- only, never prompts, errors, session secrets or non-HOME rows. Unmeasured
-- runs keep NULL token counts.
CREATE VIEW public.storyboard_run_usage WITH (security_barrier = true) AS
SELECT binding.itsaplan_project,
       item.issue_id,
       r.id AS run_id,
       r.origin,
       r.model,
       r.arm,
       r.input_tokens,
       r.cached_input_tokens,
       r.output_tokens,
       r.created_at,
       CASE WHEN r.state = 'closed' THEN r.updated_at END AS closed_at
FROM public.run AS r
JOIN public.work_item AS item
  ON item.id = r.work_item_id
  OR (r.work_item_id IS NULL AND r.issue_id IS NOT NULL AND item.issue_id = r.issue_id)
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
JOIN factory_private.issue_withheld AS flag
  ON flag.issue_key = upper(item.issue_key)
 AND flag.issue_id = item.issue_id
 AND NOT flag.withheld
WHERE binding.itsaplan_project = 'HOME'
  AND upper(item.issue_key) LIKE 'HOME-%'
  AND r.origin IN ('itsaplan', 'connector')
  AND binding.kagent_namespace <> 'factory-intsec'
  AND item.kagent_namespace <> 'factory-intsec'
  AND (r.issue_id IS NULL OR r.issue_id = item.issue_id)
  AND (r.issue_key IS NULL OR upper(r.issue_key) = upper(item.issue_key))
  AND NOT EXISTS (
      SELECT 1
      FROM factory_private.issue_withheld AS hidden
      WHERE hidden.withheld
        AND (hidden.issue_id = item.issue_id OR hidden.issue_key = upper(item.issue_key))
  )
  AND NOT EXISTS (
      SELECT 1
      FROM public.delivery_attempt AS attempt
      WHERE attempt.run_id = r.id
        AND attempt.kagent_namespace = 'factory-intsec'
  );

REVOKE ALL ON public.storyboard_run_usage FROM PUBLIC;
GRANT SELECT ON public.storyboard_run_usage TO factory_storyboard;

-- Migrations.Versions orders this file after HOME-1880, whose copy of this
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
        ('storyboard_run_usage', 'withheld'),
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
