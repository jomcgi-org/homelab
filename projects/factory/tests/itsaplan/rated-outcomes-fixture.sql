INSERT INTO repo_binding(name, owner, repo, base_branch, itsaplan_project,
    kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
VALUES ('fixture', 'org', 'repo', 'main', 'FIX', 'ns', 'coder', 'factory/', 1);

INSERT INTO work_item(id, binding_name, issue_id, issue_key, branch, agent_key,
    kagent_namespace, kagent_agent, complexity_rating, complexity_step_down)
SELECT i, 'fixture', i, 'FIX-'||i, 'branch'||i, 'coder', 'ns', 'coder', rating, step
FROM (VALUES (1,2,true), (2,2,false), (3,3,false), (4,2,NULL), (5,NULL,NULL)) w(i,rating,step);

INSERT INTO delivery_outcome(node_id, work_item_id, arm, merged_at, abandoned, review_rounds, reverted_at)
SELECT 'pr'||n, wid, arm, CASE WHEN merged THEN now() END, NOT merged, n,
       CASE WHEN n=1 THEN now() END
FROM (VALUES (1,1,'control',true), (2,1,'control',false), (3,2,'control',true),
    (4,3,'control',true), (5,4,'control',true), (6,5,'control',false),
    (7,3,'candidate',true)) p(n,wid,arm,merged);

DO $$
BEGIN
    IF (SELECT count(*) FROM factory_private.rated_arm_delivery_results) <> 5 OR EXISTS (
        SELECT * FROM (VALUES
            ('control',2,true,2,0.5,1.5,1), ('control',2,false,1,1,3,0),
            ('control',3,false,1,1,4,0), ('control',2,NULL,1,1,5,0),
            ('candidate',3,false,1,1,7,0)
        ) expected
        EXCEPT SELECT * FROM factory_private.rated_arm_delivery_results
    ) THEN
        RAISE EXCEPTION 'unexpected rated delivery groups';
    END IF;
END $$;
