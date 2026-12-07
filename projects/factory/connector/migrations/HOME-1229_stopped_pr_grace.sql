ALTER TABLE pull_request ADD COLUMN stopped_grace_since timestamptz,
    ADD COLUMN active_reopen_count integer NOT NULL DEFAULT 0;

UPDATE pull_request p SET stopped_grace_since = w.updated_at
FROM work_item w WHERE p.work_item_id = w.id AND w.state = 'stopped' AND p.state = 'open';

ALTER TABLE stopped_pr_attempt ADD COLUMN close_outcome text;
ALTER TABLE stopped_pr_attempt ADD COLUMN reopen_count integer;
