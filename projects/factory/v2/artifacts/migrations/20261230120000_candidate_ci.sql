-- candidate_ci_v1 (RFC 5, REV-1): one row says that the trusted CI runner passed the
-- full pr-checks profile on one clean commit. The key names the exact commit and
-- profile. factory-artifacts writes the row for the attester ServiceAccount only.
-- As with the review tables, only the table owner and factory_v2_artifacts have
-- access. factory_v2_intsec, factory_v2_worker, factory_broker_accounting and
-- factory_mesh_meter get no grant.
CREATE TABLE IF NOT EXISTS factory_v2.candidate_ci (
    attestation_id text NOT NULL UNIQUE CHECK (attestation_id <> ''),
    schema text NOT NULL DEFAULT 'candidate_ci_v1' CHECK (schema = 'candidate_ci_v1'),
    repository text NOT NULL CHECK (repository <> ''),
    merge_base text NOT NULL CHECK (merge_base ~ '^[0-9a-f]{40}$'),
    head_sha text NOT NULL CHECK (head_sha ~ '^[0-9a-f]{40}$'),
    tree_sha text NOT NULL CHECK (tree_sha ~ '^[0-9a-f]{40}$'),
    profile_digest text NOT NULL CHECK (profile_digest ~ '^[0-9a-f]{64}$'),
    runner_image_digest text NOT NULL CHECK (runner_image_digest ~ '^sha256:[0-9a-f]{64}$'),
    attester_subject text NOT NULL CHECK (attester_subject <> ''),
    passed_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > passed_at),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository, merge_base, head_sha, tree_sha, profile_digest)
);

REVOKE ALL ON factory_v2.candidate_ci FROM PUBLIC;

ALTER TABLE factory_v2.candidate_ci ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.candidate_ci FORCE ROW LEVEL SECURITY;

DO $$
BEGIN
    EXECUTE format('DROP POLICY IF EXISTS candidate_ci_owner ON factory_v2.candidate_ci');
    EXECUTE format('CREATE POLICY candidate_ci_owner ON factory_v2.candidate_ci FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);
END
$$;

-- Extend role provisioning with candidate_ci. factory_v2_artifacts updates a row
-- only to replace an expired attestation, and it deletes none.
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

        GRANT SELECT, INSERT, UPDATE ON factory_v2.candidate_ci TO factory_v2_artifacts;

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

        DROP POLICY IF EXISTS candidate_ci_artifacts ON factory_v2.candidate_ci;
        CREATE POLICY candidate_ci_artifacts ON factory_v2.candidate_ci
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
        REVOKE ALL ON factory_v2.candidate_ci FROM factory_v2_intsec;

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
        REVOKE ALL ON factory_v2.candidate_ci FROM factory_v2_worker;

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
        REVOKE ALL ON factory_v2.candidate_ci FROM factory_broker_accounting;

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
        REVOKE ALL ON factory_v2.candidate_ci FROM factory_mesh_meter;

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
