CREATE TABLE factory_private.coder_pool_history (
    effective_at timestamptz PRIMARY KEY DEFAULT clock_timestamp(),
    pools jsonb,
    writer_epoch bigint UNIQUE NOT NULL
);

-- Every connector, including an older binary, advances writer. A missing
-- pool declaration for that epoch leaves the entire period uncovered.
CREATE FUNCTION factory_private.start_pool_epoch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO factory_private.coder_pool_history(writer_epoch) VALUES (NEW.epoch);
    RETURN NULL;
END;
$$;
CREATE TRIGGER coder_pool_epoch AFTER INSERT OR UPDATE OF epoch ON writer
FOR EACH ROW EXECUTE FUNCTION factory_private.start_pool_epoch();

CREATE TABLE factory_private.admission_hold_interval (
    run_id bigint NOT NULL,
    agent_key text NOT NULL,
    reason text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE UNIQUE INDEX admission_hold_open ON factory_private.admission_hold_interval(run_id) WHERE ended_at IS NULL;
LOCK TABLE run IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO factory_private.admission_hold_interval(run_id, agent_key, reason, started_at)
SELECT id, agent_key, hold_reason, now() FROM run WHERE hold_reason <> '' AND state IN ('waiting','claimed');

CREATE FUNCTION track_admission_hold() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changed_at timestamptz := clock_timestamp();
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.agent_key = NEW.agent_key
       AND OLD.hold_reason = NEW.hold_reason
       AND (OLD.state IN ('waiting','claimed')) = (NEW.state IN ('waiting','claimed')) THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'INSERT' AND OLD.hold_reason <> '' THEN
        UPDATE factory_private.admission_hold_interval SET ended_at = changed_at
        WHERE run_id = OLD.id AND ended_at IS NULL;
    END IF;
    IF TG_OP <> 'DELETE' AND NEW.hold_reason <> '' AND NEW.state IN ('waiting','claimed') THEN
        INSERT INTO factory_private.admission_hold_interval VALUES (NEW.id, NEW.agent_key, NEW.hold_reason, changed_at, NULL);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER admission_hold_changed AFTER INSERT OR UPDATE OF hold_reason, state, agent_key OR DELETE ON run
FOR EACH ROW EXECUTE FUNCTION track_admission_hold();

-- Preserve historical occupancy even if the run is later deleted.
CREATE TABLE factory_private.coder_slot_interval (
    run_id bigint NOT NULL,
    agent_key text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE UNIQUE INDEX coder_slot_open ON factory_private.coder_slot_interval(run_id) WHERE ended_at IS NULL;

-- Match CountBusyRuns in connector/store/store.go.
CREATE FUNCTION public.owns_coder_slot(text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT $1 NOT IN ('closed', 'stale', 'waiting')
$$;
INSERT INTO factory_private.coder_slot_interval(run_id, agent_key, started_at)
SELECT id, agent_key, now() FROM run WHERE public.owns_coder_slot(state);

CREATE FUNCTION track_coder_slot() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    changed_at timestamptz := clock_timestamp();
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.agent_key = NEW.agent_key
       AND public.owns_coder_slot(OLD.state) = public.owns_coder_slot(NEW.state) THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'INSERT' AND public.owns_coder_slot(OLD.state) THEN
        UPDATE factory_private.coder_slot_interval SET ended_at = changed_at
        WHERE run_id = OLD.id AND ended_at IS NULL;
    END IF;
    IF TG_OP <> 'DELETE' AND public.owns_coder_slot(NEW.state) THEN
        INSERT INTO factory_private.coder_slot_interval VALUES (NEW.id, NEW.agent_key, changed_at, NULL);
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER coder_slot_changed AFTER INSERT OR UPDATE OF state, agent_key OR DELETE ON run
FOR EACH ROW EXECUTE FUNCTION track_coder_slot();
