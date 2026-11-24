-- The orders of before the migration get the default status.
SELECT id, status FROM raw_orders ORDER BY id
