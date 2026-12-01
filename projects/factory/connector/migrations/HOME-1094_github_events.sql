CREATE TABLE github_receipt (
    app bigint NOT NULL, delivery uuid NOT NULL, PRIMARY KEY (app, delivery)
);
CREATE SEQUENCE github_change;
CREATE TABLE github_fact (
    repository bigint NOT NULL, kind text NOT NULL, object_key jsonb NOT NULL,
    source_version bigint NOT NULL, fact jsonb NOT NULL, refresh boolean NOT NULL,
    change_version bigint NOT NULL UNIQUE,
    PRIMARY KEY (repository, kind, object_key)
);
GRANT USAGE ON SCHEMA public TO factory_webhook, factory_reviewer;
GRANT INSERT, SELECT ON github_receipt TO factory_webhook;
GRANT SELECT, INSERT, UPDATE ON github_fact TO factory_webhook;
GRANT USAGE ON SEQUENCE github_change TO factory_webhook;
GRANT SELECT ON github_fact TO factory_reviewer;
