-- The triage compact index (HOME-386): one row per open HOME issue. itsaplan
-- stays the record. Each triage snapshot refreshes the itsaplan fields; a
-- triage run writes the summary, size and rank.
CREATE TABLE triage_index (
    issue_key text PRIMARY KEY,
    issue_id bigint NOT NULL,
    title text NOT NULL,
    priority text,
    status text NOT NULL,
    -- Open issues that block this one, space-separated keys.
    blocked_by text NOT NULL DEFAULT '',
    description_sha256 text NOT NULL,
    size text CHECK (size IN ('S', 'M', 'L')),
    summary text,
    -- The description hash the summary was written for. A different
    -- description_sha256 asks the next triage of the issue for a new summary.
    summary_sha256 text,
    rank integer,
    refreshed_at timestamptz NOT NULL DEFAULT now()
);

-- Priority changes apply (Joe, 2026-11-30): pending until the connector
-- checks the issue again, then done, refused or stale.
ALTER TABLE triage_action DROP CONSTRAINT triage_action_result_check;
ALTER TABLE triage_action ADD CONSTRAINT triage_action_result_check
    CHECK (result IN ('observed', 'pending', 'done', 'refused', 'stale'));
ALTER TABLE triage_action
    ADD COLUMN attempts integer NOT NULL DEFAULT 0,
    ADD COLUMN applied_at timestamptz;
CREATE INDEX triage_action_pending ON triage_action (id) WHERE result = 'pending';

-- One digest of applied priority changes per UTC day.
CREATE TABLE triage_digest (
    day date PRIMARY KEY,
    changes integer NOT NULL,
    issue_id bigint,
    notified_at timestamptz
);
