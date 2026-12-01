-- HOME-1039: the connector's review round of each reviewer verdict.
-- The public storyboard numbered rounds by counting recorded verdicts
-- (HOME-1038). Rebase heads and human-gate holds then counted as rounds, and
-- a PR in review before verdicts were recorded restarted at round 1.
-- work_item.review_rounds counts the connector's review rounds instead, and
-- the storyboard's "Review rounds per PR" chart shows review_rounds + 1.
--
-- review_round is 1 plus the review rounds that the connector started for
-- the work item before the verdict completed: CI fix rounds count, rebase and
-- split rounds do not, and a hold starts no round. A round started on the
-- verdict's own head does not count, so a re-run on that head keeps its
-- number. A re-cut sets the count back to zero, as it does review_rounds.
-- The final verdict of a merged PR therefore has round review_rounds + 1.
CREATE OR REPLACE VIEW public.storyboard_reviews WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, verdict.number AS pr_number,
       verdict.head_sha, verdict.conclusion, verdict.title, verdict.summary,
       verdict.completed_at,
       1 + (
           SELECT count(*)
           FROM public.run AS round
           WHERE round.work_item_id = item.id
             AND round.origin = 'connector'
             AND round.trigger = 'review'
             AND round.created_at < verdict.completed_at
             AND round.round_head_sha IS DISTINCT FROM verdict.head_sha
             AND round.created_at > coalesce((
                 SELECT max(recut.created_at)
                 FROM public.run AS recut
                 WHERE recut.work_item_id = item.id
                   AND recut.origin = 'connector'
                   AND recut.trigger = 'recut'
                   AND recut.created_at < verdict.completed_at
             ), '-infinity')
       )::integer AS review_round
FROM public.review_verdict AS verdict
JOIN public.pull_request AS pr ON pr.id = verdict.pull_request_id
JOIN public.work_item AS item ON item.id = pr.work_item_id
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
WHERE binding.itsaplan_project = 'HOME';
