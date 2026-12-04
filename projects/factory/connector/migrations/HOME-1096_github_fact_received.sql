-- When the receiver last changed each fact, so consumers can report the
-- time from an event's commit to their action (HOME-1096).
ALTER TABLE github_fact ADD COLUMN received_at timestamptz NOT NULL DEFAULT now();
