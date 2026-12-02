ALTER TABLE pull_request ADD COLUMN mergeable text;
ALTER TABLE pull_request ADD COLUMN checks_settled boolean, ADD COLUMN ci_failing boolean;
