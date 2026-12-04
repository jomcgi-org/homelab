-- HOME-1519: why each extra review and CI round of a factory PR happened.
-- The delivery-metrics snapshot reads both, and nothing else does.

-- The reviewer's observe-only record of the head (State.Rounds): the class
-- of each blocking finding on a later head. The first record of a head
-- stays, so a re-review of one head never counts twice. NULL when the check
-- run had none, as for heads reviewed before HOME-1519.
ALTER TABLE review_verdict ADD COLUMN rounds jsonb;

-- The required CI checks on each PR head that the connector polled.
-- tree_sha is the head commit's git tree, and parent_sha its only parent
-- (NULL for a merge commit). A failure, then a pass on the same tree, is a
-- flake. A failure whose head has a child head with another tree is a real
-- failure. targets are the failing Bazel targets and tests that the
-- connector read from BuildBuddy for the failure.
CREATE TABLE ci_head (
    pull_request_id bigint NOT NULL REFERENCES pull_request (id),
    head_sha text NOT NULL,
    tree_sha text,
    parent_sha text,
    failed_at timestamptz,
    passed_at timestamptz,
    targets text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (pull_request_id, head_sha)
);

REVOKE ALL ON public.ci_head FROM PUBLIC;
