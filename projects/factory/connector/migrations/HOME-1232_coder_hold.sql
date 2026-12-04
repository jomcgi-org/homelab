ALTER TABLE work_item DROP CONSTRAINT work_item_blocked_class_check;
ALTER TABLE work_item ADD CHECK (blocked_class IN ('credential','quota','decision','outside-state','ci-unreadable','criteria','round-cap')),
    ADD COLUMN coder_hold_at timestamptz,
    ADD COLUMN coder_history_id bigint,
    ADD COLUMN coder_hold_polled_at timestamptz;
