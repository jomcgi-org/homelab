-- The triage and delivery-metrics breakers opened on 2026-12-03 (02:37Z and
-- 09:07Z) and stayed open, so neither schedule ran for over 30 hours, and on
-- 2026-12-04 the coder queue ran dry (HOME-1634). Neither schedule had
-- rolling decay, so only an operator reset could start them again. This
-- turns on decay for both, as HOME-1176 did for the pilots (HOME-993), and
-- resets both breakers once. Disabling decay later is the operator step in
-- projects/factory/connector/planner.md. On a new database this runs before
-- HOME-993_planner_decay creates the column and changes nothing.
DO $$
BEGIN
    IF EXISTS (SELECT FROM information_schema.columns
               WHERE table_schema = current_schema()
                 AND table_name = 'planner_schedule'
                 AND column_name = 'decay_enabled') THEN
        UPDATE planner_schedule SET decay_enabled = true
        WHERE name IN ('triage', 'delivery-metrics');
        PERFORM reset_planner_breaker('triage');
        PERFORM reset_planner_breaker('delivery-metrics');
    END IF;
END;
$$;
