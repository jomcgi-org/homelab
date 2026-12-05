-- Todo is recorded after the connector confirms the reviewer hold on the head.
ALTER TABLE public.human_gate_issue ADD COLUMN held_heads text[] NOT NULL DEFAULT '{}';

-- Recover previous Todo revisions from the fixed fields of gateIssueBody.
-- Match the generated summary heading before any reflected review text.
WITH heads AS (
    SELECT id, head_sha FROM public.human_gate_issue WHERE state = 'Todo'
    UNION
    SELECT gate_id, substring(split_part(payload->>'description', E'\n\n', 2)
                              FROM '^Head SHA: `([0-9a-f]{40})`[.]$')
    FROM public.human_gate_attempt
    WHERE operation IN ('create', 'update')
      AND split_part(payload->>'description', E'\n\n', 4) = 'Gated files and review findings:'
)
UPDATE public.human_gate_issue g SET held_heads = h.heads
FROM (SELECT id, array_agg(head_sha) AS heads FROM heads
      WHERE head_sha IS NOT NULL GROUP BY id) h WHERE h.id = g.id;

-- Repository identity matches the Homelab webhook binding in deploy/values.yaml.
-- Keep issue-level evidence under the connector's private schema.
CREATE VIEW factory_private.step_in AS
SELECT 'approval'::text AS kind, b.itsaplan_project AS project, w.issue_key,
       p.number AS pr, to_timestamp(f.source_version / 1000000.0) AS occurred_at
FROM public.github_fact f
JOIN public.human_gate_issue g ON f.object_key->>0 = g.number::text
    AND (f.object_key->>1) = ANY(g.held_heads)
JOIN public.pull_request p ON p.id = g.pull_request_id
JOIN public.work_item w ON w.id = p.work_item_id
JOIN public.repo_binding b ON b.name = w.binding_name
WHERE f.repository = 847803371 AND b.owner = 'jomcgi-org' AND b.repo = 'homelab'
    AND f.kind = 'pull_request_review' AND NOT f.refresh
    AND lower(f.fact->>'state') = 'approved' AND lower(f.fact->>'reviewer') = 'jomcgi'
UNION ALL
SELECT 'triage_revert', 'HOME', d.issue_key, p.number, d.applied_at
FROM public.joe_decision d
LEFT JOIN public.work_item w ON w.issue_id = d.issue_id
LEFT JOIN public.pull_request p ON p.work_item_id = w.id
WHERE EXISTS (SELECT FROM public.triage_override o
              WHERE o.later_decision_id = d.id AND o.outcome = 'reverted');
