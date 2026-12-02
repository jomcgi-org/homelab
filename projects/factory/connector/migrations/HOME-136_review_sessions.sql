-- The finished-session sweep also deletes the session of a work item that
-- waited in review for an hour.
ALTER TABLE session_deletion DROP CONSTRAINT session_deletion_reason_check;
ALTER TABLE session_deletion ADD CONSTRAINT session_deletion_reason_check
    CHECK (reason IN ('done', 'stopped', 'replaced', 'stuck', 'review'));
