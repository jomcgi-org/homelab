CREATE FUNCTION reset_planner_breaker(job text) RETURNS boolean
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE planner_schedule SET low_yield = 0 WHERE name = job;
    RETURN FOUND;
END;
$$;

ALTER TABLE planner_schedule ADD COLUMN decay_enabled boolean NOT NULL DEFAULT false;

-- An opted-in schedule counts only admissions in the trailing day toward
-- its streak. Keep the stored streak for outcomes and policy rollback.
CREATE FUNCTION planner_breaker_open(settings planner_schedule) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT settings.low_yield >= 4 AND (NOT settings.decay_enabled OR
        (SELECT count(*) FROM planner_run WHERE schedule = settings.name
         AND started_at > now() - interval '24 hours') >= 4);
$$;

CREATE FUNCTION admit_planner_run_with_decay(job text, incoming text) RETURNS boolean
LANGUAGE plpgsql AS $$
DECLARE
    settings planner_schedule%ROWTYPE;
BEGIN
    SELECT * INTO settings FROM planner_schedule WHERE name = job FOR UPDATE;
    IF NOT FOUND OR NOT settings.decay_enabled THEN
        RETURN admit_planner_run(job, incoming);
    END IF;
    IF NOT settings.enabled OR planner_breaker_open(settings) OR EXISTS (
        SELECT FROM planner_run WHERE schedule = job AND
            (finished_at IS NULL OR started_at > now() - settings.min_interval)
    ) THEN
        RETURN false;
    END IF;
    INSERT INTO planner_run(run_id, schedule) VALUES (incoming, job) ON CONFLICT DO NOTHING;
    RETURN FOUND;
END;
$$;
