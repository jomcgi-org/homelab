-- Raise homelab daily budgets above a single busy day of PR reviews and
-- autonomous feature delivery. tenant=homelab caps the sum of all atespaces,
-- so keeping it at $100/day froze every coder, reviewer and orchestrator once
-- factory-r-homelab-review spent ~$85 in one UTC day (AGENTS.md: no standing
-- dollar cap on factory execution).
--
-- Also top up funded to GREATEST(funded, used + allocated + daily_budget) so
-- the new budgets take effect immediately on rollout instead of waiting for
-- the next UTC midnight refill.
UPDATE factory_v2.mesh_meter_accounts
SET daily_budget = v.daily_budget,
    funded = GREATEST(funded, used + allocated + v.daily_budget)
FROM (VALUES
    ('tenant=homelab', 1000000000::bigint),
    ('tenant=homelab/zone=reviewer', 500000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab-review', 500000000::bigint),
    ('tenant=homelab/zone=coder', 250000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab', 250000000::bigint),
    ('tenant=homelab/factory-pool', 250000000::bigint)
) AS v(path, daily_budget)
WHERE factory_v2.mesh_meter_accounts.path = v.path;
