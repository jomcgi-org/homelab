-- A triage grant_round raises one work item's review-round cap by one round,
-- once per work item (HOME-566, triage.md). A re-cut keeps the grant, so a
-- work item never gets a second one.
ALTER TABLE work_item ADD COLUMN granted_rounds integer NOT NULL DEFAULT 0
    CHECK (granted_rounds BETWEEN 0 AND 1);
