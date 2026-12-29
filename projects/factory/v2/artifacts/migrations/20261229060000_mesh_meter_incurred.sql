-- Charges for provider work that is already done (FACT-12, MESH-10).
-- The session mesh charges a cost above its estimate as a second reservation.
-- The provider has done that work, so a refusal saves nothing. It only leaves a
-- cost that no account records. By then the turn can be over, or another call
-- can hold its slot.

-- The lock of the ledger of broker-meter. Its calls lock turn_grant and
-- turn_reservation, and so does this migration, in another order.
SELECT pg_advisory_xact_lock(798423501201);

ALTER TABLE factory_v2.turn_reservation
    ADD COLUMN IF NOT EXISTS holds_slot boolean NOT NULL DEFAULT true;

COMMENT ON COLUMN factory_v2.turn_reservation.holds_slot IS
    'False for incurred work, which counts as spend and not in active_calls';

-- Record incurred work against the grant of its turn. The arguments and the
-- result are those of broker_reserve_call. Only the grant row must exist. Its
-- state, expiry, models, concurrency and spend limit guard new work, and this
-- reservation starts none. The spend still counts, so the next call of
-- broker_reserve_call sees it.
CREATE OR REPLACE FUNCTION factory_v2.broker_reserve_incurred(
    p_reservation_id text,
    p_atespace text,
    p_actor_uid text,
    p_actor_name text,
    p_provider text,
    p_model text,
    p_micros bigint
) RETURNS TABLE (
    allowed boolean,
    reason text,
    turn_id text,
    remaining_micros bigint
)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_temp
AS $$
DECLARE
    v_grant factory_v2.turn_grant%ROWTYPE;
    v_existing factory_v2.turn_reservation%ROWTYPE;
    v_held bigint;
BEGIN
    IF p_reservation_id IS NULL OR p_reservation_id = ''
       OR p_atespace IS NULL OR p_atespace = ''
       OR p_actor_uid IS NULL OR p_actor_uid = ''
       OR p_actor_name IS NULL OR p_actor_name = ''
       OR p_provider IS NULL OR p_provider = ''
       OR p_model IS NULL OR p_model = ''
       OR p_micros IS NULL OR p_micros < 0 THEN
        RETURN QUERY SELECT false, 'invalid_request'::text, ''::text, 0::bigint;
        RETURN;
    END IF;

    -- Lock the parent before the child, as broker_reserve_call does.
    SELECT g.* INTO v_grant
    FROM factory_v2.turn_grant g
    WHERE g.atespace = p_atespace
      AND g.actor_uid = p_actor_uid
      AND g.actor_name = p_actor_name
    FOR UPDATE;

    IF NOT FOUND THEN
        RETURN QUERY SELECT false, 'grant_not_found'::text, ''::text, 0::bigint;
        RETURN;
    END IF;

    SELECT r.* INTO v_existing
    FROM factory_v2.turn_reservation r
    WHERE r.reservation_id = p_reservation_id
    FOR UPDATE;

    IF FOUND THEN
        IF v_existing.turn_id <> v_grant.turn_id
           OR v_existing.provider <> p_provider
           OR v_existing.model <> p_model
           OR v_existing.estimated_micros <> p_micros
           OR v_existing.state <> 'reserved'
           OR v_existing.holds_slot THEN
            RETURN QUERY SELECT false, 'reservation_conflict'::text, v_grant.turn_id, 0::bigint;
            RETURN;
        END IF;
        v_held := v_grant.reserved_spend_micros;
    ELSE
        UPDATE factory_v2.turn_grant g
        SET reserved_spend_micros = g.reserved_spend_micros + p_micros
        WHERE g.turn_id = v_grant.turn_id
        RETURNING g.reserved_spend_micros INTO v_held;

        INSERT INTO factory_v2.turn_reservation (
            reservation_id, turn_id, atespace, actor_uid, provider, model,
            estimated_micros, state, holds_slot
        ) VALUES (
            p_reservation_id, v_grant.turn_id, p_atespace, p_actor_uid, p_provider, p_model,
            p_micros, 'reserved', false
        );
    END IF;

    -- As in broker_reserve_call, 0 also stands for a grant without a limit.
    RETURN QUERY SELECT true, 'ok'::text, v_grant.turn_id,
        GREATEST(v_grant.max_spend_micros - v_held - v_grant.settled_spend_micros, 0);
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.broker_reserve_incurred(text, text, text, text, text, text, bigint) FROM PUBLIC;

-- Only a reservation that took a slot gives one back. The rest of this function
-- is unchanged.
CREATE OR REPLACE FUNCTION factory_v2.broker_settle_call(
    p_reservation_id text,
    p_actual_micros bigint,
    p_uncertain boolean
) RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_temp
AS $$
DECLARE
    v_turn_id text;
    v_res factory_v2.turn_reservation%ROWTYPE;
    v_actual bigint;
    v_slot integer;
BEGIN
    IF p_reservation_id IS NULL OR p_reservation_id = '' THEN
        RETURN false;
    END IF;

    SELECT r.turn_id INTO v_turn_id
    FROM factory_v2.turn_reservation r
    WHERE r.reservation_id = p_reservation_id;

    IF NOT FOUND THEN
        RETURN false;
    END IF;

    -- Lock parent turn_grant before child turn_reservation to prevent deadlocks.
    PERFORM 1
    FROM factory_v2.turn_grant g
    WHERE g.turn_id = v_turn_id
    FOR UPDATE;

    SELECT r.* INTO v_res
    FROM factory_v2.turn_reservation r
    WHERE r.reservation_id = p_reservation_id
    FOR UPDATE;

    IF NOT FOUND OR v_res.state <> 'reserved' THEN
        RETURN false;
    END IF;

    v_slot := CASE WHEN v_res.holds_slot THEN 1 ELSE 0 END;

    IF COALESCE(p_uncertain, false) THEN
        -- Uncertain outcome: release active concurrency slot, but keep estimated
        -- spend conservatively reserved until reconciled.
        UPDATE factory_v2.turn_reservation
        SET state = 'uncertain',
            actual_micros = NULL,
            settled_at = now()
        WHERE reservation_id = p_reservation_id;

        UPDATE factory_v2.turn_grant
        SET active_calls = GREATEST(active_calls - v_slot, 0)
        WHERE turn_id = v_res.turn_id;

        RETURN true;
    END IF;

    IF p_actual_micros IS NULL THEN
        -- Released before dispatch: 0 spend.
        UPDATE factory_v2.turn_reservation
        SET state = 'released',
            actual_micros = 0,
            settled_at = now()
        WHERE reservation_id = p_reservation_id;

        UPDATE factory_v2.turn_grant
        SET active_calls = GREATEST(active_calls - v_slot, 0),
            reserved_spend_micros = GREATEST(reserved_spend_micros - v_res.estimated_micros, 0)
        WHERE turn_id = v_res.turn_id;

        RETURN true;
    END IF;

    v_actual := GREATEST(p_actual_micros, 0);

    UPDATE factory_v2.turn_reservation
    SET state = 'settled',
        actual_micros = v_actual,
        settled_at = now()
    WHERE reservation_id = p_reservation_id;

    UPDATE factory_v2.turn_grant
    SET active_calls = GREATEST(active_calls - v_slot, 0),
        reserved_spend_micros = GREATEST(reserved_spend_micros - v_res.estimated_micros, 0),
        settled_spend_micros = settled_spend_micros + v_actual
    WHERE turn_id = v_res.turn_id;

    RETURN true;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.broker_lookup_grant(text, text, text) FROM PUBLIC;

REVOKE ALL ON FUNCTION factory_v2.broker_settle_call(text, bigint, boolean) FROM PUBLIC;

-- Extend role provisioning with EXECUTE on broker_reserve_incurred for the two
-- roles that have broker_reserve_call.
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
        GRANT EXECUTE ON FUNCTION factory_v2.broker_reserve_incurred(text, text, text, text, text, text, bigint) TO factory_broker_accounting;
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
        GRANT EXECUTE ON FUNCTION factory_v2.broker_reserve_incurred(text, text, text, text, text, text, bigint) TO factory_mesh_meter;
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
