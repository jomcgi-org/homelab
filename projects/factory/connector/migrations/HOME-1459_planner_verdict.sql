-- HOME-1459: the verdict of a proposal from a schedule with reproGate.
-- NULL is a proposal from a schedule without the gate. The outcome sync
-- calls mark_planner_reproducible only for NULL and CONFIRMED_BUG, so the
-- other verdicts never clear a schedule's low-yield score.
ALTER TABLE planner_proposal ADD COLUMN verdict text
    CHECK (verdict IN ('CONFIRMED_BUG', 'FALSE_POSITIVE_OR_INTENT', 'MODEL_ONLY'));
