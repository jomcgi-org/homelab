-- HOME-1706: a skip of a merged `Closes` line leaves its issue open, which
-- is a healer failure too. The healer reads such an issue again and sets
-- resolved_at once it is closed, or a person changed its status after the
-- scan. FactorySessionMergeUnclosed counts the rows still unresolved.
SET LOCAL lock_timeout = '10s';

ALTER TABLE session_merge ADD COLUMN resolved_at timestamptz;
