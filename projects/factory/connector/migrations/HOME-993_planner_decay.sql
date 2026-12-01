CREATE FUNCTION reset_planner_breaker(job text) RETURNS boolean
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE planner_schedule SET low_yield = 0 WHERE name = job;
    RETURN FOUND;
END;
$$;
