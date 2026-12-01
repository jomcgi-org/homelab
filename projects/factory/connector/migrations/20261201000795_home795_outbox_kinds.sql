-- Install the registry after historical timestamps and before HOME-prefixed
-- migrations. Each future kind migration inserts only its own kind.
CREATE TABLE outbox_kind (kind text PRIMARY KEY);
INSERT INTO outbox_kind (kind) VALUES
    ('result'), ('comment'), ('issue_done'), ('deferred_start'), ('activation'),
    ('issue_reviewing'), ('retain'), ('review_followup'), ('assessment'),
    ('manual_goal_feedback');

ALTER TABLE outbox
    DROP CONSTRAINT outbox_kind_check,
    ADD FOREIGN KEY (kind) REFERENCES outbox_kind (kind);
