CREATE TABLE factory_private.guard_probe_cleanup (
    request_id text PRIMARY KEY,
    namespace text NOT NULL,
    agent text NOT NULL,
    session_id text NOT NULL,
    caller text NOT NULL,
    revision text NOT NULL DEFAULT '',
    expected_tip text NOT NULL DEFAULT '',
    task_id text NOT NULL DEFAULT '',
    cleanup_attempt integer NOT NULL DEFAULT 1,
    retirement_evidence text CHECK (btrim(retirement_evidence) <> ''),
    retry_at timestamptz NOT NULL
);
