-- Factory v2 artifacts & durable turn grant schema (Slice 1, Track 1D).
-- Owned by factory_v2; runtime services connect as RLS-scoped roles
-- (factory_v2_artifacts, factory_v2_intsec) and factory-broker connects as
-- factory_broker_accounting with EXECUTE only on narrow SECURITY DEFINER
-- functions (FACT-12).

CREATE SCHEMA IF NOT EXISTS factory_v2;
REVOKE ALL ON SCHEMA factory_v2 FROM PUBLIC;

CREATE TABLE IF NOT EXISTS factory_v2.turn_grant (
    turn_id text PRIMARY KEY,
    workflow_id text NOT NULL,
    turn_seq integer NOT NULL,
    atespace text NOT NULL,
    pool_namespace text NOT NULL,
    pool_name text NOT NULL,
    actor_name text NOT NULL,
    actor_uid text NOT NULL DEFAULT '',
    generation bigint NOT NULL DEFAULT 1 CHECK (generation >= 1),
    state text NOT NULL CHECK (state IN ('reserved', 'active', 'committed', 'revoked', 'expired')),
    role text NOT NULL,
    model_allowlist text[] NOT NULL DEFAULT '{}',
    task_pin text NOT NULL DEFAULT '',
    input_keys jsonb NOT NULL DEFAULT '[]'::jsonb,
    output_prefix text NOT NULL,
    max_concurrency integer NOT NULL DEFAULT 1 CHECK (max_concurrency >= 0),
    active_calls integer NOT NULL DEFAULT 0 CHECK (active_calls >= 0),
    max_spend_micros bigint NOT NULL DEFAULT 0 CHECK (max_spend_micros >= 0),
    reserved_spend_micros bigint NOT NULL DEFAULT 0 CHECK (reserved_spend_micros >= 0),
    settled_spend_micros bigint NOT NULL DEFAULT 0 CHECK (settled_spend_micros >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    activated_at timestamptz,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    last_progress_at timestamptz,
    last_progress_status text NOT NULL DEFAULT '',
    CONSTRAINT turn_grant_atespace_actor_name_unique UNIQUE (atespace, actor_name),
    CONSTRAINT turn_grant_active_requires_uid CHECK (state <> 'active' OR actor_uid <> '')
);

CREATE UNIQUE INDEX IF NOT EXISTS turn_grant_atespace_actor_uid_name_uidx
    ON factory_v2.turn_grant (atespace, actor_uid, actor_name)
    WHERE actor_uid <> '';

CREATE INDEX IF NOT EXISTS turn_grant_pool_state_expires_idx
    ON factory_v2.turn_grant (pool_namespace, pool_name, state, expires_at);

CREATE TABLE IF NOT EXISTS factory_v2.turn_reservation (
    reservation_id text PRIMARY KEY,
    turn_id text NOT NULL REFERENCES factory_v2.turn_grant(turn_id),
    atespace text NOT NULL,
    actor_uid text NOT NULL CHECK (actor_uid <> ''),
    provider text NOT NULL,
    model text NOT NULL,
    estimated_micros bigint NOT NULL CHECK (estimated_micros >= 0),
    actual_micros bigint CHECK (actual_micros IS NULL OR actual_micros >= 0),
    state text NOT NULL CHECK (state IN ('reserved', 'settled', 'released', 'uncertain')),
    created_at timestamptz NOT NULL DEFAULT now(),
    settled_at timestamptz
);

CREATE INDEX IF NOT EXISTS turn_reservation_turn_state_idx
    ON factory_v2.turn_reservation (turn_id, state);

CREATE TABLE IF NOT EXISTS factory_v2.turn_blob (
    turn_id text NOT NULL REFERENCES factory_v2.turn_grant(turn_id),
    name text NOT NULL,
    s3_key text NOT NULL,
    sha256 text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (turn_id, name)
);

CREATE TABLE IF NOT EXISTS factory_v2.turn_commit (
    turn_id text PRIMARY KEY REFERENCES factory_v2.turn_grant(turn_id),
    manifest_sha256 text NOT NULL,
    manifest_json jsonb NOT NULL,
    committed_at timestamptz NOT NULL DEFAULT now()
);

REVOKE ALL ON factory_v2.turn_grant FROM PUBLIC;
REVOKE ALL ON factory_v2.turn_reservation FROM PUBLIC;
REVOKE ALL ON factory_v2.turn_blob FROM PUBLIC;
REVOKE ALL ON factory_v2.turn_commit FROM PUBLIC;

-- Enforce Row-Level Security unconditionally on every table.
ALTER TABLE factory_v2.turn_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.turn_grant FORCE ROW LEVEL SECURITY;

ALTER TABLE factory_v2.turn_reservation ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.turn_reservation FORCE ROW LEVEL SECURITY;

ALTER TABLE factory_v2.turn_blob ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.turn_blob FORCE ROW LEVEL SECURITY;

ALTER TABLE factory_v2.turn_commit ENABLE ROW LEVEL SECURITY;
ALTER TABLE factory_v2.turn_commit FORCE ROW LEVEL SECURITY;

-- Owner policies so migrations and SECURITY DEFINER functions owned by
-- factory_v2 can access all rows even with FORCE ROW LEVEL SECURITY.
DO $$
BEGIN
    EXECUTE format('DROP POLICY IF EXISTS turn_grant_owner ON factory_v2.turn_grant');
    EXECUTE format('CREATE POLICY turn_grant_owner ON factory_v2.turn_grant FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);

    EXECUTE format('DROP POLICY IF EXISTS turn_reservation_owner ON factory_v2.turn_reservation');
    EXECUTE format('CREATE POLICY turn_reservation_owner ON factory_v2.turn_reservation FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);

    EXECUTE format('DROP POLICY IF EXISTS turn_blob_owner ON factory_v2.turn_blob');
    EXECUTE format('CREATE POLICY turn_blob_owner ON factory_v2.turn_blob FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);

    EXECUTE format('DROP POLICY IF EXISTS turn_commit_owner ON factory_v2.turn_commit');
    EXECUTE format('CREATE POLICY turn_commit_owner ON factory_v2.turn_commit FOR ALL TO %I USING (true) WITH CHECK (true)', current_user);
END
$$;

-- Narrow SECURITY DEFINER functions for factory_broker_accounting (FACT-12).
-- factory_broker_accounting receives ZERO direct privileges on any table.

CREATE OR REPLACE FUNCTION factory_v2.broker_lookup_grant(
    p_atespace text,
    p_actor_uid text,
    p_actor_name text
) RETURNS TABLE (
    turn_id text,
    role text,
    model_allowlist text[],
    task_pin text,
    state text,
    max_concurrency integer,
    max_spend_micros bigint
)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = factory_v2, pg_temp
AS $$
BEGIN
    IF p_atespace IS NULL OR p_atespace = ''
       OR p_actor_uid IS NULL OR p_actor_uid = ''
       OR p_actor_name IS NULL OR p_actor_name = '' THEN
        RETURN;
    END IF;

    RETURN QUERY
    SELECT
        g.turn_id,
        g.role,
        g.model_allowlist,
        g.task_pin,
        g.state,
        g.max_concurrency,
        g.max_spend_micros
    FROM factory_v2.turn_grant g
    WHERE g.atespace = p_atespace
      AND g.actor_uid = p_actor_uid
      AND g.actor_name = p_actor_name
      AND g.state = 'active'
      AND g.revoked_at IS NULL
      AND g.expires_at > now()
    LIMIT 1;
END;
$$;

CREATE OR REPLACE FUNCTION factory_v2.broker_reserve_call(
    p_reservation_id text,
    p_atespace text,
    p_actor_uid text,
    p_actor_name text,
    p_provider text,
    p_model text,
    p_estimated_micros bigint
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
    v_remaining bigint;
BEGIN
    IF p_reservation_id IS NULL OR p_reservation_id = ''
       OR p_atespace IS NULL OR p_atespace = ''
       OR p_actor_uid IS NULL OR p_actor_uid = ''
       OR p_actor_name IS NULL OR p_actor_name = ''
       OR p_provider IS NULL OR p_provider = ''
       OR p_model IS NULL OR p_model = ''
       OR p_estimated_micros IS NULL OR p_estimated_micros < 0 THEN
        RETURN QUERY SELECT false, 'invalid_request'::text, ''::text, 0::bigint;
        RETURN;
    END IF;

    -- Lock the matching turn_grant row first (strict parent-before-child lock order).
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

    -- Check idempotency for retries with the same reservation_id.
    SELECT r.* INTO v_existing
    FROM factory_v2.turn_reservation r
    WHERE r.reservation_id = p_reservation_id
    FOR UPDATE;

    IF FOUND THEN
        IF v_existing.turn_id = v_grant.turn_id
           AND v_existing.atespace = p_atespace
           AND v_existing.actor_uid = p_actor_uid
           AND v_existing.provider = p_provider
           AND v_existing.model = p_model
           AND v_existing.estimated_micros = p_estimated_micros
           AND v_existing.state = 'reserved' THEN
            IF v_grant.max_spend_micros > 0 THEN
                v_remaining := GREATEST(v_grant.max_spend_micros - v_grant.reserved_spend_micros - v_grant.settled_spend_micros, 0);
            ELSE
                v_remaining := 0;
            END IF;
            RETURN QUERY SELECT true, 'ok'::text, v_grant.turn_id, v_remaining;
            RETURN;
        END IF;
        RETURN QUERY SELECT false, 'reservation_conflict'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF v_grant.revoked_at IS NOT NULL OR v_grant.state = 'revoked' THEN
        RETURN QUERY SELECT false, 'grant_revoked'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF v_grant.expires_at <= now() OR v_grant.state = 'expired' THEN
        RETURN QUERY SELECT false, 'grant_expired'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF v_grant.state <> 'active' THEN
        RETURN QUERY SELECT false, 'grant_inactive'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF cardinality(v_grant.model_allowlist) > 0 AND NOT (p_model = ANY(v_grant.model_allowlist)) THEN
        RETURN QUERY SELECT false, 'model_not_allowed'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF v_grant.max_concurrency > 0 AND v_grant.active_calls >= v_grant.max_concurrency THEN
        RETURN QUERY SELECT false, 'concurrency_exceeded'::text, v_grant.turn_id, 0::bigint;
        RETURN;
    END IF;

    IF v_grant.max_spend_micros > 0
       AND (v_grant.reserved_spend_micros + v_grant.settled_spend_micros + p_estimated_micros) > v_grant.max_spend_micros THEN
        v_remaining := GREATEST(v_grant.max_spend_micros - v_grant.reserved_spend_micros - v_grant.settled_spend_micros, 0);
        RETURN QUERY SELECT false, 'budget_exceeded'::text, v_grant.turn_id, v_remaining;
        RETURN;
    END IF;

    UPDATE factory_v2.turn_grant
    SET active_calls = active_calls + 1,
        reserved_spend_micros = reserved_spend_micros + p_estimated_micros
    WHERE factory_v2.turn_grant.turn_id = v_grant.turn_id;

    INSERT INTO factory_v2.turn_reservation (
        reservation_id, turn_id, atespace, actor_uid, provider, model,
        estimated_micros, state
    ) VALUES (
        p_reservation_id, v_grant.turn_id, p_atespace, p_actor_uid, p_provider, p_model,
        p_estimated_micros, 'reserved'
    );

    IF v_grant.max_spend_micros > 0 THEN
        v_remaining := GREATEST(v_grant.max_spend_micros - (v_grant.reserved_spend_micros + p_estimated_micros) - v_grant.settled_spend_micros, 0);
    ELSE
        v_remaining := 0;
    END IF;

    RETURN QUERY SELECT true, 'ok'::text, v_grant.turn_id, v_remaining;
END;
$$;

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

    IF COALESCE(p_uncertain, false) THEN
        -- Uncertain outcome: release active concurrency slot, but keep estimated
        -- spend conservatively reserved until reconciled.
        UPDATE factory_v2.turn_reservation
        SET state = 'uncertain',
            actual_micros = NULL,
            settled_at = now()
        WHERE reservation_id = p_reservation_id;

        UPDATE factory_v2.turn_grant
        SET active_calls = GREATEST(active_calls - 1, 0)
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
        SET active_calls = GREATEST(active_calls - 1, 0),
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
    SET active_calls = GREATEST(active_calls - 1, 0),
        reserved_spend_micros = GREATEST(reserved_spend_micros - v_res.estimated_micros, 0),
        settled_spend_micros = settled_spend_micros + v_actual
    WHERE turn_id = v_res.turn_id;

    RETURN true;
END;
$$;

REVOKE ALL ON FUNCTION factory_v2.broker_lookup_grant(text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION factory_v2.broker_reserve_call(text, text, text, text, text, text, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION factory_v2.broker_settle_call(text, bigint, boolean) FROM PUBLIC;

-- Idempotent role provisioning function for RLS policies and least-privilege grants.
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

        v_applied := v_applied + 1;
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'factory_v2_intsec') THEN
        GRANT USAGE ON SCHEMA factory_v2 TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_grant TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_blob TO factory_v2_intsec;
        GRANT SELECT, INSERT, UPDATE, DELETE ON factory_v2.turn_commit TO factory_v2_intsec;
        GRANT SELECT ON factory_v2.turn_reservation TO factory_v2_intsec;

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
        -- Workers access turn artifacts through the HTTP API only.
        -- Keep direct table privileges revoked and enforce non-INTSEC RLS
        -- defense-in-depth in case SELECT is ever granted later.
        REVOKE ALL ON factory_v2.turn_grant FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_reservation FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_blob FROM factory_v2_worker;
        REVOKE ALL ON factory_v2.turn_commit FROM factory_v2_worker;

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
        -- Broker has ZERO table privileges and EXECUTE only on the three
        -- SECURITY DEFINER FACT-12 functions.
        REVOKE ALL ON factory_v2.turn_grant FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_reservation FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_blob FROM factory_broker_accounting;
        REVOKE ALL ON factory_v2.turn_commit FROM factory_broker_accounting;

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
