CREATE TABLE factory_private.guard_probe_cleanup (
    session_id text PRIMARY KEY,
    caller text NOT NULL,
    retry_at timestamptz NOT NULL
);
