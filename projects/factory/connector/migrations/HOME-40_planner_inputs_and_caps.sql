-- HOME-40: the connector-generated input a planner run received, such as
-- the delivery-metrics snapshot. A retried send reuses it, and an operator
-- can read what the planner saw. Triage keeps its own triage_snapshot.
ALTER TABLE planner_run ADD COLUMN input_snapshot jsonb;

-- HOME-40: optional proposal caps per planner schedule. A schedule that sets
-- its caps counts only its own proposals against them. Schedules without
-- caps keep the shared caps of 4 a day, 6 a week and 2 delegated a day, and
-- count only the proposals of other schedules without caps. The caps are set
-- together or not at all.
ALTER TABLE planner_schedule
    ADD COLUMN max_per_day integer CHECK (max_per_day > 0),
    ADD COLUMN max_per_week integer CHECK (max_per_week > 0),
    ADD COLUMN max_delegated_per_day integer CHECK (max_delegated_per_day > 0),
    ADD CONSTRAINT planner_schedule_caps_together CHECK (
        (max_per_day IS NULL) = (max_per_week IS NULL)
        AND (max_per_day IS NULL) = (max_delegated_per_day IS NULL));

CREATE OR REPLACE FUNCTION reserve_planner_proposal(incoming text, fp text, fix text) RETURNS text
LANGUAGE plpgsql AS $$
DECLARE
    settings planner_schedule%ROWTYPE;
    route text;
    own boolean;
    daily integer;
    weekly integer;
    delegated integer;
BEGIN
    -- Serialize portfolio decisions across jobs before reading the totals.
    PERFORM pg_advisory_xact_lock(7935, 40);
    SELECT s.* INTO settings FROM planner_schedule s JOIN planner_run r
        ON r.schedule = s.name WHERE r.run_id = incoming AND r.finished_at IS NULL
        FOR UPDATE OF s, r;
    IF NOT FOUND OR fp IS NULL OR length(fp) > 256 OR
        fp !~ '^[a-z0-9._/-]+(:[a-z0-9._/-]+){3}$' OR
        split_part(fp, ':', 1) || ':' || split_part(fp, ':', 2) <> settings.namespace OR
        fix IS NULL OR fix NOT IN ('human', 'agent') THEN
        RETURN NULL;
    END IF;
    IF EXISTS (SELECT FROM planner_proposal WHERE fingerprint = fp AND
            (closed_at IS NULL OR closed_at > now() - settings.cooldown OR run_id = incoming)) THEN
        UPDATE planner_run SET deduplicated = deduplicated + 1 WHERE run_id = incoming;
        RETURN NULL;
    END IF;
    route := CASE WHEN settings.ceiling = 'delegate' AND fix = 'human'
        THEN 'joe' ELSE settings.ceiling END;
    own := settings.max_per_day IS NOT NULL;
    SELECT count(*) FILTER (WHERE p.reserved_at > now() - interval '24 hours'),
           count(*), count(*) FILTER (WHERE p.disposition = 'delegate'
               AND p.reserved_at > now() - interval '24 hours')
        INTO daily, weekly, delegated
        FROM planner_proposal p
        JOIN planner_run r ON r.run_id = p.run_id
        JOIN planner_schedule s ON s.name = r.schedule
        WHERE p.reserved_at > now() - interval '168 hours'
          AND CASE WHEN own THEN r.schedule = settings.name
                   ELSE s.max_per_day IS NULL END;
    IF (own AND (daily >= settings.max_per_day OR weekly >= settings.max_per_week
            OR (route = 'delegate' AND delegated >= settings.max_delegated_per_day)))
        OR (NOT own AND (daily >= 4 OR weekly >= 6 OR (route = 'delegate' AND delegated >= 2)))
        OR (SELECT count(*) FROM planner_proposal WHERE run_id = incoming) >= settings.per_run THEN
        UPDATE planner_run SET dropped = dropped + 1 WHERE run_id = incoming;
        RETURN NULL;
    END IF;
    INSERT INTO planner_proposal(run_id, fingerprint, disposition) VALUES (incoming, fp, route);
    RETURN route;
END;
$$;
