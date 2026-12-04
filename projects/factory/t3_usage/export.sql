-- Run on a private ledger snapshot. psql supplies all four variables.
WITH groups AS (
    SELECT :'reset_at'::bigint AS reset_at,
           CASE c.atespace WHEN :'coding' THEN 'coding' WHEN :'review' THEN 'review' END AS session_kind,
           u.model,
           CASE u.service_tier WHEN 'priority' THEN 'fast' WHEN 'default' THEN 'standard' END AS speed,
           count(*) AS records, count(*) - count(u.call_id) AS unknown_usage,
           sum(u.input_tokens) AS input_tokens, sum(u.cached_input_tokens) AS cached_input_tokens,
           sum(u.output_tokens) AS output_tokens
    FROM codex_call c LEFT JOIN codex_usage u ON u.call_id = c.id
    WHERE c.started_at >= to_timestamp(:'start_at'::bigint) AND c.started_at < to_timestamp(:'reset_at'::bigint)
      AND c.atespace IN (:'coding', :'review')
    GROUP BY 1, 2, 3, 4
)
SELECT json_build_object('start_at', :'start_at'::bigint, 'reset_at', :'reset_at'::bigint,
                         'aggregates', coalesce(json_agg(groups), '[]')) FROM groups;
