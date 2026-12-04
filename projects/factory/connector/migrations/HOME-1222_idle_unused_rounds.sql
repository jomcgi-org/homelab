ALTER TABLE work_item ADD COLUMN idle_unused_rounds integer NOT NULL DEFAULT 0;

-- The retirement belongs to the currently observed PR and head. Invalidate
-- it in the same transaction that publishes a replacement to cap readers.
CREATE FUNCTION reset_idle_review_budget() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE work_item SET idle_unused_rounds = 0
    WHERE id = OLD.work_item_id AND idle_unused_rounds <> 0;
    RETURN NEW;
END
$$;

CREATE TRIGGER reset_idle_review_budget
AFTER UPDATE OF number, head_sha ON pull_request
FOR EACH ROW WHEN (OLD.number IS DISTINCT FROM NEW.number OR OLD.head_sha IS DISTINCT FROM NEW.head_sha)
EXECUTE FUNCTION reset_idle_review_budget();
