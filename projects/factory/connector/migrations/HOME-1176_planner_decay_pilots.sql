-- Joe turned on rolling decay for the three pilots and reset the
-- delivery-health breaker on 2026-12-02 (HOME-993, HOME-1176). Disabling
-- decay later is the operator step in projects/factory/connector/planner.md.
-- Files apply in name order, so on a new database this runs before
-- HOME-993_planner_decay creates the column. A new database has no
-- schedule rows, so the migration then changes nothing.
DO $$
BEGIN
    IF EXISTS (SELECT FROM information_schema.columns
               WHERE table_schema = current_schema()
                 AND table_name = 'planner_schedule'
                 AND column_name = 'decay_enabled') THEN
        UPDATE planner_schedule SET decay_enabled = true
        WHERE name IN ('delivery-health', 'trust-drift', 'documentation-drift');
        PERFORM reset_planner_breaker('delivery-health');
    END IF;
END;
$$;
