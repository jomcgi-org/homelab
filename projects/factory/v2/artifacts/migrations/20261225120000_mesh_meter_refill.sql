-- Daily rolling budgets for the session-mesh broker-meter ledger
-- (projects/session-mesh/homelab/broker-meter/schema.sql, FACT-12 / MESH-10).
-- A new account needs an explicit daily_budget. Zero means no refill.
ALTER TABLE factory_v2.mesh_meter_accounts
    ADD COLUMN IF NOT EXISTS daily_budget bigint NOT NULL DEFAULT 0 CHECK (daily_budget >= 0),
    ADD COLUMN IF NOT EXISTS refilled_at timestamptz NOT NULL DEFAULT now();

-- Give each account that an earlier migration seeded a rolling budget of its
-- first funding ($100.00 per day).
UPDATE factory_v2.mesh_meter_accounts SET daily_budget = funded
WHERE daily_budget = 0 AND funded > 0;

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

-- Extend role provisioning with EXECUTE on the refill for the two meter roles.
-- Neither role gets UPDATE on funded, daily_budget or refilled_at.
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

        v_applied := v_applied + 1;
    END IF;

    RETURN v_applied;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.provision_roles() FROM PUBLIC;

SELECT factory_v2.provision_roles();
