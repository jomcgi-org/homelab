CREATE TABLE connector_github_checkpoint (
    binding text PRIMARY KEY,
    repository bigint NOT NULL,
    change_version bigint NOT NULL
);
