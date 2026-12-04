-- Existing limited events are classified when next eligible for a retry.
ALTER TABLE review_event ADD COLUMN limited_by_rebase boolean;
