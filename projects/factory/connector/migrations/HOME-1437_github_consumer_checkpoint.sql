-- Each GitHub webhook consumer's checkpoint: the last github_fact
-- change_version it acted on. A consumer replays rows above it after a
-- restart or a missed NOTIFY (HOME-1096, HOME-1437).
CREATE TABLE github_consumer_checkpoint (
    consumer text PRIMARY KEY,
    change_version bigint NOT NULL DEFAULT 0
);
INSERT INTO github_consumer_checkpoint (consumer) VALUES ('reviewer'), ('connector');
GRANT SELECT, UPDATE (change_version) ON github_consumer_checkpoint TO factory_reviewer;
