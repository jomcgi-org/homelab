ALTER TABLE triage_action ADD COLUMN write_attempted boolean NOT NULL DEFAULT false;
ALTER TABLE triage_action ADD COLUMN failed_check text
    CHECK (failed_check IN (
        'active_work', 'already_split', 'attempt_limit', 'blockers', 'bound_project',
        'canceled_column', 'coding_agent', 'column', 'deferred', 'description_writer',
        'done_when', 'free_slots', 'human_owned', 'no_delegate', 'open', 'parent',
        'partition', 'priority_override', 'priority_unchanged', 'priority_value',
        'recorded_stop', 'run_limit', 'same_column', 'target', 'title_writer',
        'trusted_duplicate', 'urgent'
    ));

UPDATE triage_action SET result='stale'
WHERE op='set_priority' AND result='pending' AND NOT (state_before ? 'updatedAt');

UPDATE triage_action SET state_before=state_before || '{"legacyDone":true}'::jsonb
WHERE op='set_priority' AND result='done';
