SELECT arm, complexity_rating, complexity_step_down, n, merge_rate, median_review_rounds, reverts
FROM factory_private.rated_arm_delivery_results
WHERE complexity_step_down IS NOT NULL
ORDER BY complexity_rating, complexity_step_down, arm;
