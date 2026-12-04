CREATE OR REPLACE VIEW public.storyboard_delivery AS
SELECT binding.itsaplan_project, item.issue_id, item.issue_key, item.session_id,
       item.state, item.review_rounds, pr.number AS pr_number, pr.merged_at, outcome.reverted_at
FROM public.work_item AS item
JOIN public.repo_binding AS binding ON binding.name = item.binding_name
LEFT JOIN public.pull_request AS pr ON pr.work_item_id = item.id
LEFT JOIN factory_private.issue_withheld AS flag
    ON flag.issue_key = item.issue_key AND flag.issue_id = item.issue_id
LEFT JOIN public.delivery_outcome AS outcome ON outcome.node_id = pr.node_id
    AND binding.itsaplan_project = 'HOME' AND item.issue_key LIKE 'HOME-%'
    AND flag.withheld = false;
