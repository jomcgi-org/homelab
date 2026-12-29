-- Raise homelab broker-meter daily budgets for autonomous overnight backlog
-- burn-down alongside concurrent RFC 3 features and RFC 4 experiments
-- (AGENTS.md: no standing dollar cap on factory execution; provider quota
-- windows in factory-broker still pace usage).
--
-- Top up funded immediately via GREATEST(funded, used + allocated + daily_budget)
-- so the higher pool and zone limits take effect on rollout without waiting
-- for the next UTC midnight refill.
UPDATE factory_v2.mesh_meter_accounts
SET daily_budget = v.daily_budget,
    funded = GREATEST(funded, used + allocated + v.daily_budget)
FROM (VALUES
    ('tenant=homelab', 2500000000::bigint),
    ('tenant=homelab/zone=reviewer', 1000000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab-review', 1000000000::bigint),
    ('tenant=homelab/zone=coder', 1000000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab', 1000000000::bigint),
    ('tenant=homelab/factory-pool', 1000000000::bigint),
    ('tenant=homelab/zone=orchestrator', 500000000::bigint),
    ('tenant=homelab/zone=factory_orchestrator', 500000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab-orchestrator', 500000000::bigint),
    ('tenant=homelab/atespace=factory-r-homelab-factory-orchestrator', 500000000::bigint)
) AS v(path, daily_budget)
WHERE factory_v2.mesh_meter_accounts.path = v.path;
