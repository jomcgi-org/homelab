-- Abort one turn of a resident actor and keep the actor warm (RFC 3 VAL-7).
-- The control plane raises this number on the active grant. The turn-agent
-- reads it with each heartbeat and stops the CLI when the number is higher
-- than at the start of the turn. The grants and policies of the table cover
-- the new column, so no role gets more access.
ALTER TABLE factory_v2.turn_grant
    ADD COLUMN IF NOT EXISTS abort_generation bigint NOT NULL DEFAULT 0;

COMMENT ON COLUMN factory_v2.turn_grant.abort_generation IS
    'Number of aborts that the control plane asked for in the life of this grant';
