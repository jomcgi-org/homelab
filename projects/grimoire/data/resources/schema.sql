-- Columns the factory adds to the restored hub schema. The grimoire-db-grants
-- Job runs this file before grants.sql, as the owner, in one transaction,
-- after every sync. Each change is idempotent and skips a table that a
-- restore has not created yet; the next sync adds it.
--
-- feedback.tracker_issue_id: the itsaplan issue of a filed note (HOME-1859).
-- A row filed on GitHub by the hub keeps it null.
DO $schema$
BEGIN
  IF to_regclass('grimoire.feedback') IS NOT NULL THEN
    ALTER TABLE grimoire.feedback ADD COLUMN IF NOT EXISTS tracker_issue_id bigint;
  END IF;
END
$schema$;
--
-- campaign.adventure_id: the book adventure a campaign starts from (HOME-1861).
-- Only the DM reads it, through GET /campaigns/{id}/adventure.
DO $adventure$
BEGIN
  IF to_regclass('grimoire.campaign') IS NOT NULL
    AND to_regclass('grimoire.adventure') IS NOT NULL THEN
    ALTER TABLE grimoire.campaign
      ADD COLUMN IF NOT EXISTS adventure_id uuid REFERENCES grimoire.adventure (id);
  END IF;
END
$adventure$;
