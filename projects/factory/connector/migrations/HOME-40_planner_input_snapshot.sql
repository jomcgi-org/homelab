-- HOME-40: the connector-generated input a planner run received, such as
-- the delivery-metrics snapshot. A retried send reuses it, and an operator
-- can read what the planner saw. Triage keeps its own triage_snapshot.
ALTER TABLE planner_run ADD COLUMN input_snapshot jsonb;
