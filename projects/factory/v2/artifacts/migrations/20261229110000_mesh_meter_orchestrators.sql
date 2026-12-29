-- Fund the feature and factory orchestrator zones and atespaces admitted by
-- factory-broker (projects/factory/deploy/values.yaml, RFC 3 VAL-3). An
-- atespace without an account fails closed at broker-meter with
-- reason="budget_account". The tenant account still caps the sum of all spend.
INSERT INTO factory_v2.mesh_meter_accounts (path, funded, daily_budget) VALUES
    ('tenant=homelab/zone=orchestrator', 100000000, 100000000),
    ('tenant=homelab/zone=factory_orchestrator', 100000000, 100000000),
    ('tenant=homelab/atespace=factory-r-homelab-orchestrator', 100000000, 100000000),
    ('tenant=homelab/atespace=factory-r-homelab-factory-orchestrator', 100000000, 100000000)
ON CONFLICT (path) DO NOTHING;
