ALTER TABLE planner_run ADD COLUMN audit_counts jsonb,
    ADD COLUMN audit_ids jsonb,
    ADD COLUMN audit_until timestamptz,
    ADD COLUMN audit_read_at timestamptz,
    ADD COLUMN audit_read_epoch bigint,
    ADD COLUMN audit_read_exhausted boolean NOT NULL DEFAULT false,
    ADD COLUMN audit_read_attempts integer NOT NULL DEFAULT 0,
    ADD COLUMN audit_poll_replies bigint NOT NULL DEFAULT 0,
    ADD COLUMN audit_task_reads integer NOT NULL DEFAULT 0,
    ADD COLUMN audit_task_read_epoch bigint,
    ADD COLUMN audit_task_read_at timestamptz,
    ADD COLUMN audit_task_cancels integer NOT NULL DEFAULT 0,
    ADD COLUMN audit_task_cancel_epoch bigint,
    ADD COLUMN audit_task_cancel_at timestamptz,
    ADD COLUMN audit_task_cancel_ack boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION finish_planner_run(incoming text) RETURNS boolean
LANGUAGE plpgsql AS $$
DECLARE
    job text;
BEGIN
    SELECT schedule INTO job FROM planner_run WHERE run_id = incoming;
    PERFORM 1 FROM planner_schedule WHERE name = job FOR UPDATE;
    UPDATE planner_run SET finished_at = now()
        WHERE run_id = incoming AND finished_at IS NULL;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    UPDATE planner_schedule SET low_yield =
        CASE WHEN EXISTS (
            SELECT FROM planner_run WHERE run_id = incoming AND triage_snapshot IS NOT NULL
                AND report_status = 'success' AND (dropped = 0 OR EXISTS (
                    SELECT FROM triage_action WHERE run_id = incoming))
        ) THEN 0
        -- An archived audit has done its work even on a quiet day. Failed
        -- runs, dropped proposals and missing archive results still count.
        WHEN EXISTS (SELECT FROM planner_run WHERE run_id = incoming
            AND schedule = 'memory-audit' AND report_status = 'success'
            AND audit_counts IS NOT NULL AND audit_ids IS NOT NULL AND dropped = 0
            AND (NOT EXISTS (SELECT FROM jsonb_each(audit_ids) AS group_ids
                             WHERE jsonb_array_length(group_ids.value) > 5)
                 OR EXISTS (SELECT FROM planner_proposal WHERE run_id = incoming
                            AND issue_key IS NOT NULL))) THEN 0
        WHEN EXISTS (SELECT FROM planner_proposal WHERE run_id = incoming
            AND (replay_present OR (reproducible AND closed_at IS NULL))) THEN 0 ELSE least(4, low_yield + 1) END
        WHERE name = job;
    RETURN true;
END;
$$;
