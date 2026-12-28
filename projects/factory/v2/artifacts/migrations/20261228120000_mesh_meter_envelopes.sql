-- Budget envelopes for the session-mesh broker-meter ledger
-- (projects/session-mesh/homelab/broker-meter/schema.sql, MESH-10, RFC 3 VAL-3).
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

-- The factory pool: $100.00 per UTC day for all features and work items. The
-- tenant account still caps the sum of all spend.
INSERT INTO factory_v2.mesh_meter_accounts (path, funded, daily_budget)
VALUES ('tenant=homelab/factory-pool', 100000000, 100000000)
ON CONFLICT (path) DO NOTHING;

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
    v_path constant text := '^tenant=' || v_id || '/factory-pool(/feature=' || v_id || ')?(/wi=' || v_id || ')?$';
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

-- Extend role provisioning with EXECUTE on the move for the role of broker-meter
-- only. No meter role gets INSERT on the accounts, or UPDATE on funded,
-- allocated or parent_path.
CREATE OR REPLACE FUNCTION factory_v2.provision_roles() RETURNS integer
LANGUAGE plpgsql
SET search_path = factory_v2, pg_catalog, pg_temp
AS $$
DECLARE
    v_applied integer := 0;
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_v2_artifacts') THEN
        GRANT USAGE ON SCHEMA factory_v2 TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_grant TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_blob TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_commit TO factory_v2_artifacts;
        GRANT SELECT ON factory_v2.turn_reservation TO factory_v2_artifacts;

        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.review_admission TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.review_candidate TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.review_shadow_diff TO factory_v2_artifacts;
        GRANT USAGE, SELECT ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq TO factory_v2_artifacts;

        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.work_item_generation TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.external_write_intent TO factory_v2_artifacts;

        DROP POLICY IF EXISTS turn_grant_artifacts ON factory_v2.turn_grant;
        CREATE POLICY turn_grant_artifacts ON factory_v2.turn_grant
            FOR ALL TO factory_v2_artifacts
            USING (atespace <> 'factory-intsec')
            WITH CHECK (atespace <> 'factory-intsec');

        DROP POLICY IF EXISTS turn_reservation_artifacts ON factory_v2.turn_reservation;
        CREATE POLICY turn_reservation_artifacts ON factory_v2.turn_reservation
            FOR ALL TO factory_v2_artifacts
            USING (atespace <> 'factory-intsec')
            WITH CHECK (atespace <> 'factory-intsec');

        DROP POLICY IF EXISTS turn_blob_artifacts ON factory_v2.turn_blob;
        CREATE POLICY turn_blob_artifacts ON factory_v2.turn_blob
            FOR ALL TO factory_v2_artifacts
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_blob.turn_id AND g.atespace <> 'factory-intsec'
            ))
            WITH CHECK (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_blob.turn_id AND g.atespace <> 'factory-intsec'
            ));

        DROP POLICY IF EXISTS turn_commit_artifacts ON factory_v2.turn_commit;
        CREATE POLICY turn_commit_artifacts ON factory_v2.turn_commit
            FOR ALL TO factory_v2_artifacts
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_commit.turn_id AND g.atespace <> 'factory-intsec'
            ))
            WITH CHECK (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_commit.turn_id AND g.atespace <> 'factory-intsec'
            ));

        DROP POLICY IF EXISTS review_admission_artifacts ON factory_v2.review_admission;
        CREATE POLICY review_admission_artifacts ON factory_v2.review_admission
            FOR ALL TO factory_v2_artifacts
            USING (true)
            WITH CHECK (true);

        DROP POLICY IF EXISTS review_candidate_artifacts ON factory_v2.review_candidate;
        CREATE POLICY review_candidate_artifacts ON factory_v2.review_candidate
            FOR ALL TO factory_v2_artifacts
            USING (true)
            WITH CHECK (true);

        DROP POLICY IF EXISTS review_shadow_diff_artifacts ON factory_v2.review_shadow_diff;
        CREATE POLICY review_shadow_diff_artifacts ON factory_v2.review_shadow_diff
            FOR ALL TO factory_v2_artifacts
            USING (true)
            WITH CHECK (true);

        DROP POLICY IF EXISTS work_item_generation_artifacts ON factory_v2.work_item_generation;
        CREATE POLICY work_item_generation_artifacts ON factory_v2.work_item_generation
            FOR ALL TO factory_v2_artifacts
            USING (true)
            WITH CHECK (true);

        DROP POLICY IF EXISTS external_write_intent_artifacts ON factory_v2.external_write_intent;
        CREATE POLICY external_write_intent_artifacts ON factory_v2.external_write_intent
            FOR ALL TO factory_v2_artifacts
            USING (true)
            WITH CHECK (true);

        v_applied := v_applied + 1;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_v2_intsec') THEN
        GRANT USAGE ON SCHEMA factory_v2 TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_grant TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_blob TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_commit TO factory_v2_intsec;
        GRANT SELECT ON factory_v2.turn_reservation TO factory_v2_intsec;

        REVOKE ALL ON factory_v2.review_admission FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.review_candidate FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.review_shadow_diff FROM factory_v2_intsec;
        REVOKE ALL ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.work_item_generation FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.external_write_intent FROM factory_v2_intsec;

        DROP POLICY IF EXISTS turn_grant_intsec ON factory_v2.turn_grant;
        CREATE POLICY turn_grant_intsec ON factory_v2.turn_grant
            FOR ALL TO factory_v2_intsec
            USING (atespace = 'factory-intsec')
            WITH CHECK (atespace = 'factory-intsec');

        DROP POLICY IF EXISTS turn_reservation_intsec ON factory_v2.turn_reservation;
        CREATE POLICY turn_reservation_intsec ON factory_v2.turn_reservation
            FOR ALL TO factory_v2_intsec
            USING (atespace = 'factory-intsec')
            WITH CHECK (atespace = 'factory-intsec');

        DROP POLICY IF EXISTS turn_blob_intsec ON factory_v2.turn_blob;
        CREATE POLICY turn_blob_intsec ON factory_v2.turn_blob
            FOR ALL TO factory_v2_intsec
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_blob.turn_id AND g.atespace = 'factory-intsec'
            ))
            WITH CHECK (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_blob.turn_id AND g.atespace = 'factory-intsec'
            ));

        DROP POLICY IF EXISTS turn_commit_intsec ON factory_v2.turn_commit;
        CREATE POLICY turn_commit_intsec ON factory_v2.turn_commit
            FOR ALL TO factory_v2_intsec
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_commit.turn_id AND g.atespace = 'factory-intsec'
            ))
            WITH CHECK (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_commit.turn_id AND g.atespace = 'factory-intsec'
            ));

        v_applied := v_applied + 1;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_v2_worker') THEN
        REVOKE ALL ON factory_v2.turn_grant FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_reservation FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_blob FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_commit FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.review_admission FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.review_candidate FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.review_shadow_diff FROM factory_v2_worker;
        REVOKE ALL ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.work_item_generation FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.external_write_intent FROM factory_v2_worker;

        DROP POLICY IF EXISTS turn_grant_worker ON factory_v2.turn_grant;
        CREATE POLICY turn_grant_worker ON factory_v2.turn_grant
            FOR SELECT TO factory_v2_worker
            USING (atespace <> 'factory-intsec');

        DROP POLICY IF EXISTS turn_reservation_worker ON factory_v2.turn_reservation;
        CREATE POLICY turn_reservation_worker ON factory_v2.turn_reservation
            FOR SELECT TO factory_v2_worker
            USING (atespace <> 'factory-intsec');

        DROP POLICY IF EXISTS turn_blob_worker ON factory_v2.turn_blob;
        CREATE POLICY turn_blob_worker ON factory_v2.turn_blob
            FOR SELECT TO factory_v2_worker
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_blob.turn_id AND g.atespace <> 'factory-intsec'
            ));

        DROP POLICY IF EXISTS turn_commit_worker ON factory_v2.turn_commit;
        CREATE POLICY turn_commit_worker ON factory_v2.turn_commit
            FOR SELECT TO factory_v2_worker
            USING (EXISTS (
                SELECT 1 FROM factory_v2.turn_grant g
                WHERE g.turn_id = turn_commit.turn_id AND g.atespace <> 'factory-intsec'
            ));

        v_applied := v_applied + 1;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_broker_accounting') THEN
        REVOKE ALL ON factory_v2.turn_grant FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_reservation FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_blob FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_commit FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.review_admission FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.review_candidate FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.review_shadow_diff FROM factory_broker_accounting;
        REVOKE ALL ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.work_item_generation FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.external_write_intent FROM factory_broker_accounting;

        GRANT USAGE ON SCHEMA factory_v2 TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_lookup_grant(text, text, text) TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_reserve_call(text, text, text, text, text, text, bigint) TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_settle_call(text, bigint, boolean) TO factory_broker_accounting;
        GRANT SELECT, UPDATE (used) ON factory_v2.mesh_meter_accounts TO factory_broker_accounting;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.mesh_meter_records TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_refill_accounts(timestamptz) TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_ensure_user_account(text, text, text) TO factory_broker_accounting;

        v_applied := v_applied + 1;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_mesh_meter') THEN
        REVOKE ALL ON factory_v2.turn_grant FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.turn_reservation FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.turn_blob FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.turn_commit FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.review_admission FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.review_candidate FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.review_shadow_diff FROM factory_mesh_meter;
        REVOKE ALL ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.work_item_generation FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.external_write_intent FROM factory_mesh_meter;

        GRANT USAGE ON SCHEMA factory_v2 TO factory_mesh_meter;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_reserve_call(text, text, text, text, text, text, bigint) TO factory_mesh_meter;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_settle_call(text, bigint, boolean) TO factory_mesh_meter;
        GRANT SELECT, UPDATE (used) ON factory_v2.mesh_meter_accounts TO factory_mesh_meter;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.mesh_meter_records TO factory_mesh_meter;
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_refill_accounts(timestamptz) TO factory_mesh_meter;
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_ensure_user_account(text, text, text) TO factory_mesh_meter;
        GRANT EXECUTE ON FUNCTION factory_v2.mesh_meter_move_budget(text, text, text, text, bigint, text, text) TO factory_mesh_meter;

        v_applied := v_applied + 1;
    END IF;

    RETURN v_applied;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.provision_roles() FROM PUBLIC;

SELECT factory_v2.provision_roles();
