-- A turn that finished without commits left its work item in review with no
-- PR, and no step selected it again (HOME-141). The connector now stops such
-- an item. Stop the items stranded before that change. A new itsaplan run
-- resumes each one. An activation follow-up whose completion the connector
-- still observes needs no PR, so it stays in review.
UPDATE work_item w
SET state = 'stopped', stopped_by = 'connector', stops = stops + 1, updated_at = now(),
    stopped_reason = 'its turn finished without a pull request, so delivery had nothing to review'
WHERE w.state = 'review'
    AND w.turn_attempt_id IS NOT DISTINCT FROM w.synced_attempt_id
    AND NOT EXISTS (SELECT 1 FROM pull_request p WHERE p.work_item_id = w.id)
    AND NOT EXISTS (SELECT 1 FROM run r WHERE r.work_item_id = w.id
        AND r.state NOT IN ('closed', 'stale'))
    AND NOT EXISTS (SELECT 1 FROM outbox o
        WHERE o.kind = 'activation' AND o.payload->>'followupId' = w.issue_id::text
            AND o.delivered_at IS NULL AND o.abandoned_at IS NULL);
