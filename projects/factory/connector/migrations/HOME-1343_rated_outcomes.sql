ALTER TABLE work_item ADD COLUMN complexity_step_down boolean;

CREATE VIEW factory_private.rated_arm_delivery_results WITH (security_invoker = true) AS
SELECT p.arm, w.complexity_rating, w.complexity_step_down, count(*) AS n,
       avg(p.merged::int) AS merge_rate,
       percentile_cont(0.5) WITHIN GROUP (ORDER BY p.review_rounds) AS median_review_rounds,
       count(*) FILTER (WHERE p.reverted) AS reverts
FROM pr_delivery_results p
JOIN work_item w ON w.id = p.work_item_id
WHERE w.complexity_rating IS NOT NULL
GROUP BY p.arm, w.complexity_rating, w.complexity_step_down;
