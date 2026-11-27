-- The orders of before the migration get their amount in cents, stored.
SELECT id, amount_cents FROM orders ORDER BY id
