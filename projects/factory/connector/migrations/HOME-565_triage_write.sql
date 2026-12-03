ALTER TABLE triage_action ADD COLUMN write_attempted boolean NOT NULL DEFAULT false;
ALTER TABLE triage_action ADD COLUMN failed_check text;
