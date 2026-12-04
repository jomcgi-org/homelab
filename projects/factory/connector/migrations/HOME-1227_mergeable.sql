ALTER TABLE pull_request ADD COLUMN mergeable text;
ALTER TABLE pull_request ADD COLUMN polled_wait text, ADD COLUMN ci_failing boolean, ADD COLUMN review_wait text;
