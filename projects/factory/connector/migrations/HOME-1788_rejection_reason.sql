ALTER TABLE triage_index ADD COLUMN IF NOT EXISTS rejected boolean NOT NULL DEFAULT false,
    ADD COLUMN rejection_reason text;

-- A database that ran the earlier rejected-flag migration can still
-- have rationale in the legacy digest column.
UPDATE triage_index SET rejection_reason=summary, summary=NULL, summary_sha256=NULL
WHERE rejected;

-- Readers of index rows must pass the same free-text embargo for the
-- rationale as for the ordinary summary. This includes future logins.
CREATE POLICY triage_rejection_visibility ON public.triage_index
    AS RESTRICTIVE FOR SELECT TO PUBLIC
    USING (rejection_reason IS NULL OR NOT factory_private.factory_reader_text_hidden(rejection_reason));
