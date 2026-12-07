-- The claiming attempt can retry its tracker write using the original UTC day.
ALTER TABLE activation_followup ADD COLUMN recheck_attempt bigint,
    ADD COLUMN recheck_date date,
    ADD COLUMN recheck_run bigint;
