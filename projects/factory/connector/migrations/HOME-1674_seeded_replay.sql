ALTER TABLE planner_proposal ADD COLUMN replay_present boolean NOT NULL DEFAULT false;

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
        WHEN EXISTS (SELECT FROM planner_proposal WHERE run_id = incoming
            AND (replay_present OR (reproducible AND closed_at IS NULL))) THEN 0 ELSE least(4, low_yield + 1) END
        WHERE name = job;
    RETURN true;
END;
$$;
