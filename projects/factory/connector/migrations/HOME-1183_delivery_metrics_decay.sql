-- On fresh installs the first schedule sync sets the insert default.
DO $$
BEGIN
    IF EXISTS (SELECT FROM information_schema.columns
               WHERE table_schema = current_schema()
                 AND table_name = 'planner_schedule'
                 AND column_name = 'decay_enabled') THEN
        UPDATE planner_schedule SET decay_enabled = true WHERE name = 'delivery-metrics';
    END IF;
END;
$$;
