-- Fund the remaining atespaces that factory-broker admits. The first seed
-- (20261224010000_mesh_meter.sql) covered the coder, reviewer, planner,
-- operator, explorer and intsec atespaces only. An atespace without an account
-- fails closed at the meter, so a new allowed atespace needs a row here.
-- The tenant account still caps the sum of all atespaces.
INSERT INTO factory_v2.mesh_meter_accounts (path, funded) VALUES
    ('tenant=homelab/atespace=pilot-systrap', 100000000),
    ('tenant=homelab/atespace=factory-memory-audit', 100000000),
    ('tenant=homelab/atespace=factory-fable', 100000000),
    ('tenant=homelab/atespace=factory-arbiter', 100000000),
    ('tenant=homelab/atespace=storyboard-agent', 100000000),
    ('tenant=homelab/atespace=t3-operator', 100000000),
    ('tenant=homelab/atespace=discord-1501965852042330302', 100000000),
    ('tenant=homelab/atespace=discord-unsafe', 100000000)
ON CONFLICT (path) DO NOTHING;
