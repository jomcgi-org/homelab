CREATE TABLE factory_private.guard_probe_cleanup (
    request_id text PRIMARY KEY,
    namespace text NOT NULL,
    agent text NOT NULL,
    session_id text NOT NULL,
    caller text NOT NULL,
    retry_at timestamptz NOT NULL
);
