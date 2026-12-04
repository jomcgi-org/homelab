-- Escaped defects (HOME-1520, connector/escaped-defects.md). The connector
-- scans main for 14 days after each factory merge. A later fix or revert
-- whose deleted or changed lines blame to the merge commit is a candidate.

-- One scan cursor per merged delivery. (checked_until, checked_sha) is the
-- last fix read, in (committer time, SHA) order. scan_until is the
-- persisted upper bound, so a retry or a restart reads the same interval
-- again; while it is set, the next page is due at once.
CREATE TABLE escape_scan (
    node_id text PRIMARY KEY REFERENCES delivery_outcome(node_id) ON DELETE CASCADE,
    checked_until timestamptz NOT NULL,
    checked_sha text NOT NULL DEFAULT '',
    scan_until timestamptz,
    retry_at timestamptz,
    -- Failed scans in a row. At the limit the scan skips to the bound.
    failures integer NOT NULL DEFAULT 0,
    -- The scan skipped files of the merge, a fix, or lines it could not read.
    partial boolean NOT NULL DEFAULT false
);

-- One row per original PR and fixed behaviour. The behaviour is the fix
-- commit's first Refs key, or its SHA prefix without one. A rejected rule
-- keeps the row out of the escape rate. shown_at is when a delivery-metrics
-- planner snapshot first listed the defect in to_judge; the 24-hour
-- judgment window starts there, so an unshown candidate never lapses.
CREATE TABLE escaped_defect (
    node_id text NOT NULL REFERENCES delivery_outcome(node_id) ON DELETE CASCADE,
    behaviour text NOT NULL CHECK (behaviour ~ '^[a-z0-9._/-]+$'),
    fix_sha text NOT NULL,
    fixed_at timestamptz NOT NULL,
    subject text NOT NULL,
    paths text[] NOT NULL,
    rule text NOT NULL CHECK (rule IN ('candidate', 'revert', 'same_issue', 'planned_follow_up')),
    found_at timestamptz NOT NULL,
    shown_at timestamptz,
    PRIMARY KEY (node_id, behaviour)
);
