CREATE TABLE admission_hold_interval (
    run_id bigint NOT NULL REFERENCES run(id) ON DELETE CASCADE,
    reason text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE UNIQUE INDEX admission_hold_open ON admission_hold_interval(run_id) WHERE ended_at IS NULL;
LOCK TABLE run IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO admission_hold_interval(run_id, reason, started_at)
SELECT id, hold_reason, now() FROM run WHERE hold_reason <> '' AND state IN ('waiting','claimed');

CREATE FUNCTION track_admission_hold() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changed_at timestamptz := clock_timestamp();
BEGIN
    IF OLD.hold_reason <> '' AND OLD.state IN ('waiting','claimed')
       AND NEW.hold_reason = OLD.hold_reason AND NEW.state IN ('waiting','claimed') THEN
        RETURN NEW;
    END IF;
    UPDATE admission_hold_interval SET ended_at = changed_at
    WHERE run_id = NEW.id AND ended_at IS NULL;
    IF NEW.hold_reason <> '' AND NEW.state IN ('waiting','claimed') THEN
        INSERT INTO admission_hold_interval VALUES (NEW.id, NEW.hold_reason, changed_at, NULL);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER admission_hold_updated AFTER UPDATE OF hold_reason, state ON run
FOR EACH ROW WHEN (OLD.hold_reason IS DISTINCT FROM NEW.hold_reason OR OLD.state IS DISTINCT FROM NEW.state)
EXECUTE FUNCTION track_admission_hold();
