-- NUMERIC(20,0) holds every uint64. The ledger checks available capacity
-- before it updates counters. PostgreSQL never adds signed BIGINT amounts.
CREATE TABLE IF NOT EXISTS mesh_meter_accounts (
    path TEXT COLLATE "C" NOT NULL,
    unit_kind TEXT COLLATE "C" NOT NULL,
    strategy TEXT NOT NULL DEFAULT '',
    funded NUMERIC(20,0) NOT NULL DEFAULT 0,
    outstanding_cap NUMERIC(20,0) NOT NULL DEFAULT 0,
    outstanding NUMERIC(20,0) NOT NULL DEFAULT 0,
    used NUMERIC(20,0) NOT NULL DEFAULT 0,
    spent NUMERIC(20,0) NOT NULL DEFAULT 0,
    PRIMARY KEY (path, unit_kind)
);

CREATE TABLE IF NOT EXISTS mesh_meter_jti_claims (
    jti TEXT PRIMARY KEY,
    holder_id TEXT NOT NULL,
    request_hash BYTEA,
    subject_path TEXT NOT NULL,
    basis_hash BYTEA NOT NULL
);

-- Existing ledgers backfill these fields from the original request protobuf.
ALTER TABLE mesh_meter_jti_claims ADD COLUMN IF NOT EXISTS subject_path TEXT;
ALTER TABLE mesh_meter_jti_claims ADD COLUMN IF NOT EXISTS basis_hash BYTEA;

CREATE TABLE IF NOT EXISTS mesh_meter_limits (
    jti TEXT REFERENCES mesh_meter_jti_claims (jti),
    unit_kind TEXT NOT NULL,
    has_cap BOOLEAN NOT NULL,
    jti_cap NUMERIC(20,0) NOT NULL,
    used NUMERIC(20,0) NOT NULL DEFAULT 0,
    spent NUMERIC(20,0) NOT NULL DEFAULT 0,
    PRIMARY KEY (jti, unit_kind),
    CHECK (spent <= used AND (NOT has_cap OR used <= jti_cap))
);

CREATE TABLE IF NOT EXISTS mesh_meter_reservations (
    reservation_id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL UNIQUE,
    request_pb BYTEA NOT NULL,
    original_pb BYTEA NOT NULL,
    unit_kind TEXT NOT NULL,
    account_paths TEXT[] NOT NULL,
    jti TEXT REFERENCES mesh_meter_jti_claims (jti),
    epoch NUMERIC(20,0) NOT NULL,
    seq NUMERIC(20,0) NOT NULL DEFAULT 0,
    spent NUMERIC(20,0) NOT NULL DEFAULT 0,
    authorized NUMERIC(20,0) NOT NULL DEFAULT 0,
    unresolved_json TEXT NOT NULL DEFAULT '[]',
    expires_at TIMESTAMPTZ NOT NULL,
    -- PostgreSQL timestamps only store microseconds.
    expires_submicro SMALLINT NOT NULL DEFAULT 0,
    ttl_ns BIGINT NOT NULL,
    final BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE INDEX IF NOT EXISTS mesh_meter_expiry
    ON mesh_meter_reservations (expires_at, expires_submicro) WHERE NOT final;

CREATE INDEX IF NOT EXISTS mesh_meter_account_paths
    ON mesh_meter_reservations USING GIN (account_paths) WHERE NOT final;

CREATE INDEX IF NOT EXISTS mesh_meter_jti_open
    ON mesh_meter_reservations (jti) WHERE NOT final AND jti IS NOT NULL;

CREATE TABLE IF NOT EXISTS mesh_meter_usage_events (
    usage_event_id TEXT PRIMARY KEY,
    attempt_id TEXT NOT NULL,
    event_pb BYTEA NOT NULL
);

CREATE TABLE IF NOT EXISTS mesh_meter_infra_cpu (
    activation_key TEXT PRIMARY KEY,
    max_cpu_ms NUMERIC(20,0) NOT NULL
);

ALTER TABLE mesh_meter_reservations
    ADD COLUMN IF NOT EXISTS held NUMERIC(20,0),
    ADD COLUMN IF NOT EXISTS amounts_json TEXT NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS attempt_epoch NUMERIC(20,0) NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS expired BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS last_hash BYTEA;
