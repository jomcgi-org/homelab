-- Joe turned on rolling decay for the three pilots and reset the
-- delivery-health breaker on 2026-12-02 (HOME-993). Rows the connector has
-- not synced yet are not changed. Disabling decay later is the operator
-- step in projects/factory/connector/planner.md.
UPDATE planner_schedule SET decay_enabled = true
WHERE name IN ('delivery-health', 'trust-drift', 'documentation-drift');

SELECT reset_planner_breaker('delivery-health');
