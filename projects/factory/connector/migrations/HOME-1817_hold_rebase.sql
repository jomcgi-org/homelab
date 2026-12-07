-- A rebase-only round on a work item that waits for a person (a coder hold
-- or the review-round cap). The item stays blocked while the round runs.
ALTER TABLE run ADD COLUMN hold_rebase boolean NOT NULL DEFAULT false;
