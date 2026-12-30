-- Add the perf pool to the budget tree (RFC 4 section 9). FactoryOrchestrator
-- moves units between the factory pool and the perf pool, and PerfOrchestrator
-- pays for its experiments from the perf pool:
--
--   tenant=T/factory-pool/perf                          the perf pool
--   tenant=T/factory-pool/perf/exp=HOME-N               an experiment
--   tenant=T/factory-pool/perf/exp=HOME-N/explorer=eK   one of its explorers
--
-- The paths without /perf stay valid for the experiments that an operator
-- starts. In the function, only v_path changes. CREATE OR REPLACE keeps the
-- EXECUTE grant of factory_mesh_meter, and broker-meter holds the same text in
-- its schema.sql.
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
    -- A work item is in the pool or in a feature. An explorer is in its experiment,
    -- and an experiment is in the pool or in the perf pool.
    v_path constant text := '^tenant=' || v_id || '/factory-pool((/feature=' || v_id || ')?(/wi=' || v_id || ')?'
        || '|/perf|(/perf)?/exp=' || v_id || '(/explorer=' || v_id || ')?)$';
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

-- The perf pool starts empty. It has no daily budget, because it is a child of
-- the factory pool.
INSERT INTO factory_v2.mesh_meter_accounts (path, funded, parent_path)
VALUES ('tenant=homelab/factory-pool/perf', 0, 'tenant=homelab/factory-pool')
ON CONFLICT (path) DO NOTHING;
