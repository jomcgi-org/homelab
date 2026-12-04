ALTER TABLE run ADD COLUMN round_head_tree text;
ALTER TABLE review_event DROP CONSTRAINT review_event_disposition_check,
    ADD CONSTRAINT review_event_disposition_check CHECK (
        disposition IN ('acted', 'stale_head', 'untrusted', 'duplicate', 'round_limit', 'no_progress')
    );
ALTER TABLE review_event ADD COLUMN required_ci boolean NOT NULL DEFAULT false;
