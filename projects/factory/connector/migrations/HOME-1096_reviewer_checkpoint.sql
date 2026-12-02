CREATE TABLE reviewer_github_checkpoint (
    singleton boolean PRIMARY KEY CHECK (singleton),
    change_version bigint NOT NULL
);
INSERT INTO reviewer_github_checkpoint VALUES (true, 0);
GRANT SELECT, UPDATE (change_version) ON reviewer_github_checkpoint TO factory_reviewer;
