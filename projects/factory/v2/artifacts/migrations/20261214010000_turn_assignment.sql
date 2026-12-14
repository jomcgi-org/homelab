-- Persist actor turn assignment parameters alongside the durable turn grant.
ALTER TABLE factory_v2.turn_grant
    ADD COLUMN IF NOT EXISTS assignment jsonb NOT NULL DEFAULT '{}'::jsonb;
