-- HOME-2910. Only the standard artifacts service can read or write these records.
CREATE TABLE factory_v2.outcome_merge (
    node_id text PRIMARY KEY,
    repo text NOT NULL,
    branch text NOT NULL CHECK (branch = 'main'),
    pr_number integer NOT NULL,
    merge_sha text NOT NULL,
    issue_key text NOT NULL DEFAULT '',
    author_login text NOT NULL,
    is_factory boolean NOT NULL,
    merged_at timestamptz NOT NULL,
    reverted_at timestamptz,
    reverts_pr integer,
    reverts_sha text,
    review_rounds integer,
    ci_fix_rounds integer,
    start_to_merge_seconds bigint,
    rebase_rounds integer,
    coder_tokens bigint,
    reviewer_tokens bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repo, pr_number)
);
CREATE INDEX outcome_merge_time ON factory_v2.outcome_merge (merged_at);
CREATE INDEX outcome_merge_issue ON factory_v2.outcome_merge (issue_key, merged_at);

CREATE TABLE factory_v2.escape_scan (
    node_id text PRIMARY KEY REFERENCES factory_v2.outcome_merge,
    checked_until timestamptz NOT NULL,
    checked_sha text NOT NULL DEFAULT '',
    scan_until timestamptz,
    failures integer NOT NULL DEFAULT 0,
    retry_at timestamptz,
    partial boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE factory_v2.escaped_defect (
    node_id text REFERENCES factory_v2.outcome_merge,
    behaviour text NOT NULL,
    fix_sha text NOT NULL,
    fixed_at timestamptz NOT NULL,
    subject text NOT NULL,
    paths text[] NOT NULL,
    rule text NOT NULL,
    shown_at timestamptz,
    replay_proposal_key text,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (node_id, behaviour)
);

CREATE TABLE factory_v2.fix_verdict (
    issue_key text PRIMARY KEY,
    project text NOT NULL,
    fingerprint text NOT NULL,
    metric text NOT NULL,
    cause text NOT NULL,
    state text NOT NULL DEFAULT 'filed' CHECK (state IN ('filed','merged','observing','decided','dropped')),
    issue_id bigint NOT NULL,
    baseline double precision,
    baseline_sample integer NOT NULL,
    baseline_from timestamptz NOT NULL,
    baseline_to timestamptz NOT NULL,
    filed_at timestamptz NOT NULL,
    pr_number integer,
    merge_sha text,
    merged_at timestamptz,
    rolled_out_at timestamptz,
    window_end timestamptz,
    live_revision text,
    after_value double precision,
    after_sample integer,
    verdict text CHECK (verdict IN ('accepted','rejected','inconclusive')),
    reason text,
    dropped_reason text,
    checked_at timestamptz,
    commented_at timestamptz,
    decided_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((verdict IS NOT NULL) = (state = 'decided')),
    CHECK (verdict IS NULL OR (reason IS NOT NULL AND decided_at IS NOT NULL AND decided_at >= window_end + interval '1 hour')),
    CHECK (state NOT IN ('merged','observing','decided') OR (merged_at IS NOT NULL AND merge_sha IS NOT NULL)),
    CHECK ((state IN ('observing','decided')) = (rolled_out_at IS NOT NULL)),
    CHECK (rolled_out_at IS NULL OR (rolled_out_at >= merged_at AND window_end IS NOT NULL
        AND window_end BETWEEN rolled_out_at + interval '72 hours' AND rolled_out_at + interval '168 hours'))
);
CREATE INDEX fix_verdict_due ON factory_v2.fix_verdict (project, checked_at);
CREATE INDEX fix_verdict_fingerprint ON factory_v2.fix_verdict (fingerprint);

-- Only the check time and comment receipt can change after a decision.
CREATE FUNCTION factory_v2.fix_verdict_final() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF OLD.verdict IS NOT NULL AND (TG_OP = 'DELETE' OR
        (to_jsonb(NEW) - ARRAY['checked_at','commented_at','updated_at']) IS DISTINCT FROM
        (to_jsonb(OLD) - ARRAY['checked_at','commented_at','updated_at'])) THEN
        RAISE EXCEPTION 'fix verdict % is final', OLD.issue_key;
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END
$$;
REVOKE ALL ON FUNCTION factory_v2.fix_verdict_final() FROM PUBLIC;
CREATE TRIGGER fix_verdict_final BEFORE UPDATE OR DELETE ON factory_v2.fix_verdict
    FOR EACH ROW EXECUTE FUNCTION factory_v2.fix_verdict_final();

CREATE TABLE factory_v2.human_step_in (
    step_in_id text PRIMARY KEY,
    kind text NOT NULL,
    issue_key text NOT NULL,
    pr_number integer NOT NULL,
    actor text NOT NULL,
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX human_step_in_time ON factory_v2.human_step_in (occurred_at);

CREATE TABLE factory_v2.scheduled_pass_run (
    turn_id text PRIMARY KEY,
    pass_name text NOT NULL,
    bucket text NOT NULL,
    status text NOT NULL,
    skip_reason text NOT NULL DEFAULT '',
    input_digest text NOT NULL DEFAULT '',
    evidence_json jsonb,
    outcome_json jsonb,
    items_processed integer NOT NULL DEFAULT 0,
    items_created integer NOT NULL DEFAULT 0,
    items_skipped integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    applied_at timestamptz
);
CREATE INDEX scheduled_pass_run_time ON factory_v2.scheduled_pass_run (pass_name, created_at DESC);

CREATE TABLE factory_v2.pass_proposal (
    id bigserial PRIMARY KEY,
    turn_id text NOT NULL REFERENCES factory_v2.scheduled_pass_run,
    pass_name text NOT NULL,
    fingerprint text NOT NULL,
    issue_key text NOT NULL,
    issue_id bigint NOT NULL,
    disposition text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (turn_id, fingerprint)
);
CREATE INDEX pass_proposal_time ON factory_v2.pass_proposal (pass_name, fingerprint, created_at DESC);
REVOKE ALL ON SEQUENCE factory_v2.pass_proposal_id_seq FROM PUBLIC;

REVOKE ALL ON factory_v2.outcome_merge FROM PUBLIC;
ALTER TABLE factory_v2.outcome_merge ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.outcome_merge FORCE ROW LEVEL SECURITY;
CREATE POLICY outcome_merge_owner ON factory_v2.outcome_merge
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.escape_scan FROM PUBLIC;
ALTER TABLE factory_v2.escape_scan ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.escape_scan FORCE ROW LEVEL SECURITY;
CREATE POLICY escape_scan_owner ON factory_v2.escape_scan
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.escaped_defect FROM PUBLIC;
ALTER TABLE factory_v2.escaped_defect ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.escaped_defect FORCE ROW LEVEL SECURITY;
CREATE POLICY escaped_defect_owner ON factory_v2.escaped_defect
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.fix_verdict FROM PUBLIC;
ALTER TABLE factory_v2.fix_verdict ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.fix_verdict FORCE ROW LEVEL SECURITY;
CREATE POLICY fix_verdict_owner ON factory_v2.fix_verdict
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.human_step_in FROM PUBLIC;
ALTER TABLE factory_v2.human_step_in ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.human_step_in FORCE ROW LEVEL SECURITY;
CREATE POLICY human_step_in_owner ON factory_v2.human_step_in
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.scheduled_pass_run FROM PUBLIC;
ALTER TABLE factory_v2.scheduled_pass_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.scheduled_pass_run FORCE ROW LEVEL SECURITY;
CREATE POLICY scheduled_pass_run_owner ON factory_v2.scheduled_pass_run
    FOR ALL TO current_user USING (true) WITH CHECK (true);

REVOKE ALL ON factory_v2.pass_proposal FROM PUBLIC;
ALTER TABLE factory_v2.pass_proposal ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.pass_proposal FORCE ROW LEVEL SECURITY;
CREATE POLICY pass_proposal_owner ON factory_v2.pass_proposal
    FOR ALL TO current_user USING (true) WITH CHECK (true);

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

        GRANT USAGE, SELECT ON SEQUENCE factory_v2.pass_proposal_id_seq TO factory_v2_artifacts;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.outcome_merge TO factory_v2_artifacts;
        DROP POLICY IF EXISTS outcome_merge_artifacts ON factory_v2.outcome_merge;
        CREATE POLICY outcome_merge_artifacts ON factory_v2.outcome_merge
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.escape_scan TO factory_v2_artifacts;
        DROP POLICY IF EXISTS escape_scan_artifacts ON factory_v2.escape_scan;
        CREATE POLICY escape_scan_artifacts ON factory_v2.escape_scan
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.escaped_defect TO factory_v2_artifacts;
        DROP POLICY IF EXISTS escaped_defect_artifacts ON factory_v2.escaped_defect;
        CREATE POLICY escaped_defect_artifacts ON factory_v2.escaped_defect
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.fix_verdict TO factory_v2_artifacts;
        DROP POLICY IF EXISTS fix_verdict_artifacts ON factory_v2.fix_verdict;
        CREATE POLICY fix_verdict_artifacts ON factory_v2.fix_verdict
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.human_step_in TO factory_v2_artifacts;
        DROP POLICY IF EXISTS human_step_in_artifacts ON factory_v2.human_step_in;
        CREATE POLICY human_step_in_artifacts ON factory_v2.human_step_in
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.scheduled_pass_run TO factory_v2_artifacts;
        DROP POLICY IF EXISTS scheduled_pass_run_artifacts ON factory_v2.scheduled_pass_run;
        CREATE POLICY scheduled_pass_run_artifacts ON factory_v2.scheduled_pass_run
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.pass_proposal TO factory_v2_artifacts;
        DROP POLICY IF EXISTS pass_proposal_artifacts ON factory_v2.pass_proposal;
        CREATE POLICY pass_proposal_artifacts ON factory_v2.pass_proposal
            FOR ALL TO factory_v2_artifacts USING (true) WITH CHECK (true);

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
        REVOKE ALL ON factory_v2.outcome_merge FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.escape_scan FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.escaped_defect FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.fix_verdict FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.human_step_in FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.scheduled_pass_run FROM factory_v2_intsec;
        REVOKE ALL ON factory_v2.pass_proposal FROM factory_v2_intsec;
        REVOKE ALL ON SEQUENCE factory_v2.pass_proposal_id_seq FROM factory_v2_intsec;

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
        REVOKE ALL ON factory_v2.outcome_merge FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.escape_scan FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.escaped_defect FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.fix_verdict FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.human_step_in FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.scheduled_pass_run FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.pass_proposal FROM factory_v2_worker;
        REVOKE ALL ON SEQUENCE factory_v2.pass_proposal_id_seq FROM factory_v2_worker;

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
        REVOKE ALL ON factory_v2.outcome_merge FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.escape_scan FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.escaped_defect FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.fix_verdict FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.human_step_in FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.scheduled_pass_run FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.pass_proposal FROM factory_broker_accounting;
        REVOKE ALL ON SEQUENCE factory_v2.pass_proposal_id_seq FROM factory_broker_accounting;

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
        REVOKE ALL ON factory_v2.outcome_merge FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.escape_scan FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.escaped_defect FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.fix_verdict FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.human_step_in FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.scheduled_pass_run FROM factory_mesh_meter;
        REVOKE ALL ON factory_v2.pass_proposal FROM factory_mesh_meter;
        REVOKE ALL ON SEQUENCE factory_v2.pass_proposal_id_seq FROM factory_mesh_meter;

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
