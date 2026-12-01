-- A continuation whose sends kagent refused up to the budget records its one
-- RevertSession call here before it sends it (HOME-141).
ALTER TABLE delivery_attempt ADD COLUMN reverted_at timestamptz;
