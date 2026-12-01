CREATE VIEW accepted_actor_call AS
SELECT a.id, a.context_id, a.kagent_namespace, min(c.actor_uid) AS actor_uid,
       max(c.started_at) AS last_call
FROM delivery_attempt a JOIN codex_call c ON c.delivery_attempt_id = a.id
WHERE a.state = 'accepted' AND c.atespace = a.kagent_namespace
    AND c.session_id = lower(a.context_id)
GROUP BY a.id
HAVING min(c.actor_uid) = max(c.actor_uid) AND min(c.actor_uid) <> '';

CREATE TABLE unassigned_worker_loss (
    attempt_id bigint PRIMARY KEY REFERENCES delivery_attempt(id),
    session_id text NOT NULL,
    actor_uid text NOT NULL,
    crashed_at timestamptz NOT NULL,
    actor_version bigint NOT NULL CHECK (actor_version > 0)
);
GRANT SELECT ON accepted_actor_call TO factory_reaper;
GRANT INSERT ON unassigned_worker_loss TO factory_reaper;

ALTER TABLE cancellation ADD COLUMN worker_loss boolean NOT NULL DEFAULT false;
GRANT SELECT (attempt_id, session_id, actor_uid, actor_version, crashed_at),
      UPDATE (actor_version, crashed_at) ON unassigned_worker_loss TO factory_reaper;

CREATE VIEW worker_loss_scan_ready AS
SELECT EXISTS (SELECT 1 FROM schema_migrations
               WHERE version = 'HOME-403_unassigned_worker') AS ready;
GRANT SELECT ON worker_loss_scan_ready TO factory_reaper;
