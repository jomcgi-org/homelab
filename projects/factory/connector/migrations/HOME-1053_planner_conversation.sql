ALTER TABLE planner_run
    ADD COLUMN conversation boolean NOT NULL DEFAULT false,
    ADD COLUMN opening_message text,
    ADD COLUMN reply_deadline timestamptz,
    ADD COLUMN reply_event_id text UNIQUE,
    ADD COLUMN continuation text;
