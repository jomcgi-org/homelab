-- HOME-1038: PR titles and reviewer verdicts for the public storyboard.
-- The public storyboard shows each PR's title and the independent reviewer's
-- verdict on each head (HOME-965). The connector records both from the PR
-- polls that it already makes, so the publisher needs no GitHub access.

-- The PR title as GitHub reported it on the last poll.
ALTER TABLE pull_request ADD COLUMN title text;

-- The binding's trusted reviewer check on each PR head that it completed
-- with success or failure. number is the PR number when the check ran: a
-- re-cut (HOME-756) reuses the pull_request row for a new PR. title and
-- summary are the check run's output, as GitHub shows it on the public PR.
-- Rounds that completed before this migration have no rows.
CREATE TABLE review_verdict (
    pull_request_id bigint NOT NULL REFERENCES pull_request (id),
    head_sha text NOT NULL,
    number integer NOT NULL,
    conclusion text NOT NULL CHECK (conclusion IN ('success', 'failure')),
    title text NOT NULL,
    summary text NOT NULL,
    completed_at timestamptz NOT NULL,
    PRIMARY KEY (pull_request_id, head_sha)
);

REVOKE ALL ON public.review_verdict FROM PUBLIC;

-- The PR of each HOME work item: its number, title and the time the
-- connector recorded it. After a re-cut the row holds the new PR, but its
-- created_at is still that of the first PR, so opened_at is NULL.
-- The publisher checks the project and issue labels before it reads a row.
CREATE VIEW public.storyboard_pull_requests WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, pr.number AS pr_number, pr.title,
       CASE WHEN item.recuts = 0 THEN pr.created_at END AS opened_at
FROM public.work_item AS item
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
JOIN public.pull_request AS pr ON pr.work_item_id = item.id
WHERE binding.itsaplan_project = 'HOME';

REVOKE ALL ON public.storyboard_pull_requests FROM PUBLIC;
GRANT SELECT ON public.storyboard_pull_requests TO factory_storyboard;

-- The reviewer's verdicts on the PR heads of each HOME work item.
CREATE VIEW public.storyboard_reviews WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, verdict.number AS pr_number,
       verdict.head_sha, verdict.conclusion, verdict.title, verdict.summary,
       verdict.completed_at
FROM public.review_verdict AS verdict
JOIN public.pull_request AS pr ON pr.id = verdict.pull_request_id
JOIN public.work_item AS item ON item.id = pr.work_item_id
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
WHERE binding.itsaplan_project = 'HOME';

REVOKE ALL ON public.storyboard_reviews FROM PUBLIC;
GRANT SELECT ON public.storyboard_reviews TO factory_storyboard;
