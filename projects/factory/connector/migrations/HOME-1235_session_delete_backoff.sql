ALTER TABLE session_deletion
    ADD COLUMN refused_since timestamptz,
    ADD COLUMN retry_at timestamptz,
    ADD COLUMN retry_delay interval;
