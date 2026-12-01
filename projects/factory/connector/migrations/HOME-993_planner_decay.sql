-- Anchor decay at admission so the time spent running counts toward the interval.
ALTER TABLE planner_schedule ADD COLUMN yield_checked_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN recovery_used boolean NOT NULL DEFAULT false;

CREATE FUNCTION effective_planner_low_yield(settings planner_schedule) RETURNS integer
LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN settings.low_yield = 4 AND NOT settings.recovery_used
        AND settings.yield_checked_at <= now() - interval '6 hours'
        THEN 3 ELSE settings.low_yield END;
$$;

CREATE FUNCTION reset_planner_breaker(job text) RETURNS boolean
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE planner_schedule SET low_yield = 0, recovery_used = false, yield_checked_at = now() WHERE name = job;
    RETURN FOUND;
END;
$$;

CREATE FUNCTION admit_planner_run_v2(job text, incoming text) RETURNS boolean
LANGUAGE plpgsql AS $$
DECLARE
    settings planner_schedule%ROWTYPE;
BEGIN
    SELECT * INTO settings FROM planner_schedule WHERE name = job FOR UPDATE;
    IF NOT FOUND OR NOT settings.enabled OR effective_planner_low_yield(settings) >= 4 OR EXISTS (
        SELECT FROM planner_run WHERE schedule = job AND
            (finished_at IS NULL OR started_at > now() - settings.min_interval)
    ) THEN
        RETURN false;
    END IF;
    INSERT INTO planner_run(run_id, schedule) VALUES (incoming, job)
        ON CONFLICT DO NOTHING;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    UPDATE planner_schedule SET recovery_used = settings.low_yield = 4,
        yield_checked_at = now() WHERE name = job;
    RETURN true;
END;
$$;
