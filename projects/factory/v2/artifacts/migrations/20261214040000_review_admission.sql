-- Factory v2 Slice 2: shared transactional review admission (FACT-406, HOME-1728-1),
-- candidate_review_v1 store, and shadow-diff persistence.
-- Accessible only to the table owner and factory_v2_artifacts (strict least privilege;
-- factory_v2_intsec, factory_v2_worker, and factory_broker_accounting receive no grants).

CREATE TABLE IF NOT EXISTS factory_v2.review_admission (
    admission_id text PRIMARY KEY,
    pool_key text NOT NULL,
    repo_key text NOT NULL,
    pr_number integer NOT NULL DEFAULT 0 CHECK (pr_number >= 0),
    head_sha text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('post_push', 'pre_push')),
    priority_tier integer NOT NULL DEFAULT 0,
    starve_after_seconds integer NOT NULL DEFAULT 900 CHECK (starve_after_seconds >= 0),
    state text NOT NULL CHECK (state IN ('queued', 'admitted', 'released', 'cancelled')),
    workflow_id text NOT NULL,
    enqueued_at timestamptz NOT NULL DEFAULT now(),
    admitted_at timestamptz,
    lease_expires_at timestamptz,
    released_at timestamptz
);

CREATE INDEX IF NOT EXISTS review_admission_pool_state_priority_idx
    ON factory_v2.review_admission (pool_key, state, priority_tier, enqueued_at);

CREATE INDEX IF NOT EXISTS review_admission_repo_pr_state_idx
    ON factory_v2.review_admission (repo_key, pr_number, state);

CREATE TABLE IF NOT EXISTS factory_v2.review_candidate (
    basis_hash text PRIMARY KEY,
    repo_key text NOT NULL,
    author_app text NOT NULL,
    branch text NOT NULL,
    commit_sha text NOT NULL,
    tree_sha text NOT NULL,
    merge_base text NOT NULL,
    rules_digest text NOT NULL,
    turn_id text NOT NULL,
    findings_blob_key text NOT NULL,
    findings_sha256 text NOT NULL,
    coverage_complete boolean NOT NULL DEFAULT false,
    unresolved_hold boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS review_candidate_repo_commit_idx
    ON factory_v2.review_candidate (repo_key, commit_sha);

CREATE TABLE IF NOT EXISTS factory_v2.review_shadow_diff (
    diff_id bigserial PRIMARY KEY,
    repo_key text NOT NULL,
    pr_number integer NOT NULL CHECK (pr_number >= 0),
    head_sha text NOT NULL,
    v2_verdict text NOT NULL,
    v2_round_class text NOT NULL,
    v2_findings_count integer NOT NULL DEFAULT 0 CHECK (v2_findings_count >= 0),
    v2_blocking_count integer NOT NULL DEFAULT 0 CHECK (v2_blocking_count >= 0),
    v2_gates_json jsonb NOT NULL DEFAULT '[]'::jsonb,
    v2_merge_group boolean NOT NULL DEFAULT false,
    v1_verdict text NOT NULL DEFAULT '',
    v1_findings_count integer NOT NULL DEFAULT 0 CHECK (v1_findings_count >= 0),
    v1_gates_json jsonb NOT NULL DEFAULT '[]'::jsonb,
    parity_ok boolean NOT NULL DEFAULT false,
    diff_summary text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS review_shadow_diff_repo_pr_head_idx
    ON factory_v2.review_shadow_diff (repo_key, pr_number, head_sha, created_at DESC);

REVOKE ALL ON factory_v2.review_admission FROM PUBLIC;
REVOKE ALL ON factory_v2.review_candidate FROM PUBLIC;
REVOKE ALL ON factory_v2.review_shadow_diff FROM PUBLIC;
REVOKE ALL ON SEQUENCE factory_v2.review_shadow_diff_diff_id_seq FROM PUBLIC;

-- Enforce Row-Level Security unconditionally on every review table.
ALTER TABLE factory_v2.review_admission ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.review_admission FORCE ROW LEVEL SECURITY;

ALTER TABLE factory_v2.review_candidate ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.review_candidate FORCE ROW LEVEL SECURITY;

ALTER TABLE factory_v2.review_shadow_diff ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.review_shadow_diff FORCE ROW LEVEL SECURITY;

DO $$
BEGIN
    EXECUTE format('DROP POLICY IF EXISTS review_admission_owner ON factory_v2.review_admission');
    EXECUTE format('CREATE POLICY review_admission_owner ON factory_v2.review_admission FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);

    EXECUTE format('DROP POLICY IF EXISTS review_candidate_owner ON factory_v2.review_candidate');
    EXECUTE format('CREATE POLICY review_candidate_owner ON factory_v2.review_candidate FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);

    EXECUTE format('DROP POLICY IF EXISTS review_shadow_diff_owner ON factory_v2.review_shadow_diff');
    EXECUTE format('CREATE POLICY review_shadow_diff_owner ON factory_v2.review_shadow_diff FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);
END
$$;

-- Extend idempotent role provisioning so factory_v2_artifacts receives grants on
-- the review tables while factory_v2_intsec, factory_v2_worker, and
-- factory_broker_accounting remain denied.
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

        GRANT USAGE ON SCHEMA factory_v2 TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_lookup_grant(text, text, text) TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_reserve_call(text, text, text, text, text, text, bigint) TO factory_broker_accounting;
        GRANT EXECUTE ON FUNCTION factory_v2.broker_settle_call(text, bigint, boolean) TO factory_broker_accounting;

        v_applied := v_applied + 1;
    END IF;

    RETURN v_applied;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.provision_roles() FROM PUBLIC;

SELECT factory_v2.provision_roles();
