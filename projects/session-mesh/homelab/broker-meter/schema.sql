-- Apply as the factory_v2 owner before starting the meter. Fund every
-- tenant-qualified subject prefix in microdollars before issuing tokens. An
-- actor inside a zone or atespace spends that scope and needs no own row.
CREATE TABLE IF NOT EXISTS factory_v2.mesh_meter_accounts (
    path text PRIMARY KEY,
    funded bigint NOT NULL CHECK (funded >= 0),
    used bigint NOT NULL DEFAULT 0 CHECK (used BETWEEN 0 AND funded)
);

-- Claim, request, reservation, event and CPU records share one retention
-- policy. A reservation has a lease until the FACT-12 close commits.
CREATE TABLE IF NOT EXISTS factory_v2.mesh_meter_records (
    kind text NOT NULL,
    id text NOT NULL,
    body jsonb NOT NULL,
    retain_until timestamptz NOT NULL,
    lease_until timestamptz,
    PRIMARY KEY (kind, id)
);
-- The old writer sent events synchronously without delivery state. Treat
-- historical rows as delivered. New event inserts explicitly start pending.
ALTER TABLE factory_v2.mesh_meter_records
    ADD COLUMN IF NOT EXISTS delivered boolean NOT NULL DEFAULT TRUE;
CREATE INDEX IF NOT EXISTS mesh_meter_pending_events
    ON factory_v2.mesh_meter_records (id) WHERE kind = 'event' AND NOT delivered;
CREATE INDEX IF NOT EXISTS mesh_meter_due
    ON factory_v2.mesh_meter_records (lease_until) WHERE lease_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS mesh_meter_retention
    ON factory_v2.mesh_meter_records (retain_until) WHERE lease_until IS NULL;

GRANT SELECT, UPDATE (used) ON factory_v2.mesh_meter_accounts TO factory_broker_accounting;
GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.mesh_meter_records TO factory_broker_accounting;
