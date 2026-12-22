-- Schema additions the factory applies to the restored hub schema. The
-- grimoire-db-grants Job runs this file before grants.sql, as the owner, in
-- one transaction, after every sync. Each change is idempotent and skips a
-- table that a restore has not created yet; the next sync adds it.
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
--
-- fact_extraction_job: per-viewer fact extraction queue (HOME-1837).
-- Replaces the hub's shared routine-jobs table and matches FactExtractionJob
-- in projects/grimoire/api/grimoire/models.py.
DO $fact_queue$
BEGIN
  IF to_regclass('grimoire.campaign') IS NOT NULL
    AND to_regclass('grimoire.game_session') IS NOT NULL THEN
    CREATE TABLE IF NOT EXISTS grimoire.fact_extraction_job (
      name text PRIMARY KEY,
      campaign_id uuid NOT NULL REFERENCES grimoire.campaign (id) ON DELETE CASCADE,
      session_id uuid NOT NULL REFERENCES grimoire.game_session (id) ON DELETE CASCADE,
      viewer_key text NOT NULL,
      status text NOT NULL DEFAULT 'queued',
      attempts integer NOT NULL DEFAULT 0,
      claimed_by text,
      claimed_at timestamptz,
      finished_at timestamptz,
      summary text,
      created_at timestamptz NOT NULL DEFAULT now(),
      CONSTRAINT fact_extraction_job_status_chk CHECK (status IN ('queued', 'done', 'failed'))
    );
    CREATE INDEX IF NOT EXISTS fact_extraction_job_status_idx
      ON grimoire.fact_extraction_job (status, created_at);
  END IF;
END
$fact_queue$;
--
-- chunk_extraction_attempt: when a chunk that has no extraction marker may be
-- tried again (HOME-2069). Matches ChunkExtractionAttempt in
-- projects/grimoire/api/grimoire/models.py.
DO $extraction_attempt$
BEGIN
  IF to_regclass('grimoire.knowledge_chunk') IS NOT NULL THEN
    CREATE TABLE IF NOT EXISTS grimoire.chunk_extraction_attempt (
      chunk_id uuid NOT NULL REFERENCES grimoire.knowledge_chunk (id) ON DELETE CASCADE,
      model text NOT NULL,
      prompt_version text NOT NULL,
      attempts integer NOT NULL,
      retry_at timestamptz NOT NULL,
      PRIMARY KEY (chunk_id, model, prompt_version)
    );
  END IF;
END
$extraction_attempt$;
--
-- DM private notes (kind = 'dm', HOME-996): widen note_kind_chk and
-- embedding_play_audience_chk from ('character', 'party') to include 'dm'.
DO $dm_notes$
BEGIN
  IF to_regclass('grimoire.note') IS NOT NULL
    AND NOT EXISTS (
      SELECT 1 FROM pg_constraint
      WHERE conrelid = to_regclass('grimoire.note')
        AND conname = 'note_kind_chk'
        AND pg_get_constraintdef(oid) ~ $re$'character'[^)]*'party'[^)]*'dm'$re$
    ) THEN
    ALTER TABLE grimoire.note
      DROP CONSTRAINT IF EXISTS note_kind_chk,
      ADD CONSTRAINT note_kind_chk CHECK (kind IN ('character', 'party', 'dm'));
  END IF;
  IF to_regclass('grimoire.embedding') IS NOT NULL
    AND NOT EXISTS (
      SELECT 1 FROM pg_constraint
      WHERE conrelid = to_regclass('grimoire.embedding')
        AND conname = 'embedding_play_audience_chk'
        AND pg_get_constraintdef(oid) ~ $re$'character'[^)]*'party'[^)]*'dm'$re$
    ) THEN
    ALTER TABLE grimoire.embedding
      DROP CONSTRAINT IF EXISTS embedding_play_audience_chk,
      ADD CONSTRAINT embedding_play_audience_chk CHECK (
        (embeddable_kind IN ('entity', 'chunk') AND campaign_id IS NULL
          AND audience IS NULL AND audience_pc_ids IS NULL AND dm_readable IS NULL)
        OR (embeddable_kind IN ('note', 'event', 'transcript', 'fact')
          AND campaign_id IS NOT NULL AND audience IS NOT NULL
          AND audience_pc_ids IS NOT NULL AND (
            (embeddable_kind = 'note' AND audience IN ('character', 'party', 'dm')
              AND dm_readable IS NOT NULL)
            OR (embeddable_kind IN ('event', 'transcript')
              AND audience IN ('table', 'dm', 'pcs'))
            OR (embeddable_kind = 'fact' AND audience IN ('table', 'pcs')
              AND author_member_id IS NULL AND dm_readable IS NULL)
          ))
      );
  END IF;
END
$dm_notes$;
