-- Delivery retries survive planner completion and connector restarts.
ALTER TABLE planner_run
    ADD COLUMN pending_delivery jsonb,
    ADD COLUMN delivery_retry_at timestamptz,
    ADD CHECK ((pending_delivery IS NULL) = (delivery_retry_at IS NULL));

CREATE INDEX planner_run_delivery_due ON planner_run (delivery_retry_at, run_id)
    WHERE delivery_retry_at IS NOT NULL;
