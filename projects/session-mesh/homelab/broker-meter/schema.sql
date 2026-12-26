-- Apply as the factory_v2 owner before starting the meter. Fund every
-- tenant-qualified subject prefix in microdollars before issuing tokens. An
-- actor inside a zone or atespace spends that scope and needs no own row.
CREATE TABLE IF NOT EXISTS factory_v2.mesh_meter_accounts (
    path text PRIMARY KEY,
    funded bigint NOT NULL CHECK (funded >= 0),
    used bigint NOT NULL DEFAULT 0 CHECK (used BETWEEN 0 AND funded)
);
-- daily_budget is the rolling budget per UTC day. Zero means no refill.
ALTER TABLE factory_v2.mesh_meter_accounts
    ADD COLUMN IF NOT EXISTS daily_budget bigint NOT NULL DEFAULT 0 CHECK (daily_budget >= 0),
    ADD COLUMN IF NOT EXISTS refilled_at timestamptz NOT NULL DEFAULT now();

-- Top up each budgeted account once per UTC day. funded only grows, and used
-- stays as it is, so open holds and recorded spend keep their conservation
-- (MESH-10). An idle account never holds more than one daily_budget.
-- The meter roles choose p_now, so clamp it to the database clock. Otherwise a
-- caller could pass future days and mint budget without UPDATE (funded).
CREATE OR REPLACE FUNCTION factory_v2.mesh_meter_refill_accounts(
    p_now timestamptz DEFAULT now()
) RETURNS integer
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_catalog, pg_temp
AS $$
DECLARE
    v_now timestamptz := LEAST(p_now, now());
    v_count integer;
BEGIN
    UPDATE factory_v2.mesh_meter_accounts
    SET funded = GREATEST(funded, used + daily_budget),
        refilled_at = v_now
    WHERE daily_budget > 0
      AND date_trunc('day', v_now AT TIME ZONE 'UTC') > date_trunc('day', refilled_at AT TIME ZONE 'UTC');
    GET DIAGNOSTICS v_count = ROW_COUNT;
    RETURN v_count;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.mesh_meter_refill_accounts(timestamptz) FROM PUBLIC;

-- default_user_daily_budget of an atespace account is the daily budget that each
-- new user below it gets. Zero means that the atespace has no user accounts.
ALTER TABLE factory_v2.mesh_meter_accounts
    ADD COLUMN IF NOT EXISTS default_user_daily_budget bigint NOT NULL DEFAULT 0
        CHECK (default_user_daily_budget >= 0);

-- Open the account of one user below an atespace that has a default user
-- budget, and report whether the atespace has one. An atespace without a default
-- gets no user accounts. The meter roles have no INSERT, so they cannot choose
-- the budget. An account that exists keeps its own budget.
CREATE OR REPLACE FUNCTION factory_v2.mesh_meter_ensure_user_account(
    p_tenant text,
    p_atespace text,
    p_user text
) RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_catalog, pg_temp
AS $$
DECLARE
    v_id constant text := '^[A-Za-z0-9_.-]{1,128}$';
    v_parent text;
    v_budget bigint;
BEGIN
    -- A slash or an equals sign would name another account. NULL is no match.
    IF (p_tenant ~ v_id AND p_atespace ~ v_id AND p_user ~ v_id) IS NOT TRUE THEN
        RETURN false;
    END IF;
    v_parent := 'tenant=' || p_tenant || '/atespace=' || p_atespace;

    SELECT a.default_user_daily_budget INTO v_budget
    FROM factory_v2.mesh_meter_accounts a
    WHERE a.path = v_parent;
    IF NOT FOUND OR v_budget <= 0 THEN
        RETURN false;
    END IF;

    INSERT INTO factory_v2.mesh_meter_accounts (path, funded, daily_budget)
    VALUES (v_parent || '/user=' || p_user, v_budget, v_budget)
    ON CONFLICT (path) DO NOTHING;
    RETURN true;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.mesh_meter_ensure_user_account(text, text, text) FROM PUBLIC;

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
GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_refill_accounts(timestamptz) TO factory_broker_accounting;
GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_ensure_user_account(text, text, text) TO factory_broker_accounting;
