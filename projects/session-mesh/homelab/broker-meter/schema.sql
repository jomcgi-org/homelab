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

-- allocated is the part of funded that the account gave to its children. The
-- spend of a child stays inside that part, so a call debits only the lowest
-- envelope. A child has no daily budget, because a refill there would add units
-- that no parent holds.
ALTER TABLE factory_v2.mesh_meter_accounts
    ADD COLUMN IF NOT EXISTS allocated bigint NOT NULL DEFAULT 0
        CHECK (allocated >= 0 AND used + allocated <= funded),
    ADD COLUMN IF NOT EXISTS parent_path text
        REFERENCES factory_v2.mesh_meter_accounts (path)
        CHECK (parent_path IS NULL OR daily_budget = 0);
CREATE INDEX IF NOT EXISTS mesh_meter_children
    ON factory_v2.mesh_meter_accounts (parent_path) WHERE parent_path IS NOT NULL;

-- Top up each budgeted account once per UTC day. funded only grows, and used
-- and allocated stay as they are, so open holds, recorded spend and envelopes
-- keep their conservation (MESH-10). After a refill an account has at least one
-- daily_budget that it can spend or allocate.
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
    SET funded = GREATEST(funded, used + allocated + daily_budget),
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
-- policy. A reservation has a lease until the FACT-12 close commits. A budget
-- record is the audit of one move and has no end of retention.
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

-- Move free units inside one tree of envelopes, and write the audit record in
-- the same transaction. This function is the only way for a meter role to
-- change funded or allocated. It moves units and never adds any.
--
--   allocate  from a parent to its direct child, which it opens if necessary
--   transfer  between two open accounts of one tree
--   reclaim   all free units of a child back to its direct parent
--
-- The outcome is ok, invalid, conflict (the request ID has other arguments),
-- missing (no such account) or insufficient (not enough free units). A replay
-- returns the first receipt and moves nothing. The receipts have no end of
-- retention, because a late replay must not move the units again.
CREATE OR REPLACE FUNCTION factory_v2.mesh_meter_move_budget(
    p_op text,
    p_request_id text,
    p_from text,
    p_to text,
    p_amount bigint,
    p_reason text,
    p_caller text,
    OUT outcome text,
    OUT receipt jsonb
)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_catalog, pg_temp
AS $$
DECLARE
    v_id constant text := '[A-Za-z0-9_.-]{1,128}';
    -- A work item is in the pool or in a feature. An explorer or the reviewer
    -- replay is in its experiment, and an experiment is in the pool or in the
    -- perf pool.
    v_path constant text := '^tenant=' || v_id || '/factory-pool((/feature=' || v_id || ')?(/wi=' || v_id || ')?'
        || '|/perf|(/perf)?/exp=' || v_id || '(/explorer=' || v_id || '|/replay=eval)?)$';
    v_request constant jsonb := jsonb_build_object(
        'op', p_op, 'from', p_from, 'to', p_to, 'amount', p_amount, 'reason', p_reason);
    v_amount bigint := p_amount;
    v_free bigint;
BEGIN
    -- NULL is no match, so each check must be true.
    IF (p_request_id ~ ('^' || v_id || '$')
        AND p_from ~ v_path AND p_to ~ v_path AND p_from <> p_to
        AND split_part(p_from, '/', 1) = split_part(p_to, '/', 1)
        AND length(p_reason) BETWEEN 1 AND 1024
        AND length(p_caller) BETWEEN 1 AND 256
        AND CASE p_op
            WHEN 'allocate' THEN p_amount > 0 AND regexp_replace(p_to, '/[^/]+$', '') = p_from
            WHEN 'transfer' THEN p_amount > 0
            WHEN 'reclaim' THEN p_amount IS NULL AND regexp_replace(p_from, '/[^/]+$', '') = p_to
            ELSE false
        END) IS NOT TRUE THEN
        outcome := 'invalid';
        RETURN;
    END IF;

    -- The lock of every meter transaction. broker-meter already holds it.
    PERFORM pg_advisory_xact_lock(798423501201);

    SELECT r.body INTO receipt FROM factory_v2.mesh_meter_records r
    WHERE r.kind = 'budget' AND r.id = p_request_id;
    IF FOUND THEN
        outcome := 'ok';
        IF receipt->'request' IS DISTINCT FROM v_request THEN
            outcome := 'conflict';
            receipt := NULL;
        END IF;
        RETURN;
    END IF;

    SELECT a.funded - a.used - a.allocated INTO v_free
    FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_from;
    IF NOT FOUND OR (p_op <> 'allocate' AND NOT EXISTS (
        SELECT 1 FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_to
    )) THEN
        outcome := 'missing';
        RETURN;
    END IF;
    IF p_op = 'reclaim' THEN
        v_amount := v_free;
    ELSIF v_amount > v_free THEN
        outcome := 'insufficient';
        RETURN;
    END IF;
    IF p_op = 'allocate' THEN
        INSERT INTO factory_v2.mesh_meter_accounts (path, funded, parent_path)
        VALUES (p_to, 0, p_from)
        ON CONFLICT (path) DO NOTHING;
    END IF;

    -- Walk from both ends to the root. The two walks cancel at each common
    -- ancestor. Each other account changes funded, and its parent changes
    -- allocated by the same amount.
    WITH RECURSIVE walk AS (
        SELECT a.path, a.parent_path, -v_amount AS units
        FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_from
        UNION ALL
        SELECT a.path, a.parent_path, v_amount
        FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_to
        UNION ALL
        SELECT a.path, a.parent_path, w.units
        FROM walk w JOIN factory_v2.mesh_meter_accounts a ON a.path = w.parent_path
    ), net AS (
        SELECT w.path, w.parent_path, sum(w.units)::bigint AS units
        FROM walk w GROUP BY w.path, w.parent_path
    )
    UPDATE factory_v2.mesh_meter_accounts a
    SET funded = a.funded + n.units,
        allocated = a.allocated + COALESCE(
            (SELECT sum(c.units) FROM net c WHERE c.parent_path = a.path), 0)::bigint
    FROM net n
    WHERE a.path = n.path;

    outcome := 'ok';
    receipt := jsonb_build_object(
        'request', v_request, 'amount', v_amount, 'caller', p_caller, 'at', now(),
        'from', (SELECT to_jsonb(a) FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_from),
        'to', (SELECT to_jsonb(a) FROM factory_v2.mesh_meter_accounts a WHERE a.path = p_to));
    INSERT INTO factory_v2.mesh_meter_records (kind, id, body, retain_until)
    VALUES ('budget', p_request_id, receipt, 'infinity');
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.mesh_meter_move_budget(text, text, text, text, bigint, text, text) FROM PUBLIC;

GRANT SELECT, UPDATE (used) ON factory_v2.mesh_meter_accounts TO factory_broker_accounting;
GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.mesh_meter_records TO factory_broker_accounting;
GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_refill_accounts(timestamptz) TO factory_broker_accounting;
GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_ensure_user_account(text, text, text) TO factory_broker_accounting;
-- Only the role of broker-meter moves budget between envelopes.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_mesh_meter') THEN
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_move_budget(text, text, text, text, bigint, text, text) TO factory_mesh_meter;
    END IF;
END $$;
