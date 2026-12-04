-- Pre-upgrade connectors consume pending priority rows through an unguarded endpoint.
ALTER TABLE triage_action DROP CONSTRAINT triage_action_result_check;
ALTER TABLE triage_action ADD CONSTRAINT triage_action_result_check
    CHECK (result IN ('observed', 'pending', 'board_queued', 'done', 'refused', 'stale'));
CREATE INDEX triage_action_board_queue ON triage_action (attempts, id) WHERE result='board_queued';

ALTER TABLE triage_action ADD COLUMN write_attempted boolean NOT NULL DEFAULT false;
ALTER TABLE triage_action ADD COLUMN failed_check text
    CHECK (failed_check IN (
        'active_work', 'already_split', 'attempt_limit', 'blockers', 'bound_project',
        'canceled_column', 'coding_agent', 'column', 'deferred', 'description_writer',
        'done_when', 'free_slots', 'human_owned', 'no_delegate', 'open', 'parent',
        'partition', 'priority_snapshot', 'priority_override', 'priority_unchanged', 'priority_value',
        'recorded_stop', 'run_limit', 'same_column', 'target', 'title_writer',
        'trusted_duplicate', 'urgent'
    ));

UPDATE triage_action SET result='stale'
WHERE op='set_priority' AND result='pending';

UPDATE triage_action SET state_before=state_before || '{"legacyDone":true}'::jsonb
WHERE op='set_priority' AND result='done';
