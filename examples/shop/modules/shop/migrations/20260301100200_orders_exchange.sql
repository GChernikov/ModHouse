-- +modhouse up
-- The one statement that cannot be repeated, alone: the views find the new table by name.
-- +modhouse allow non_idempotent_statement: alone in its file, checked before a re-run
EXCHANGE TABLES raw_orders_new AND raw_orders ON CLUSTER '{cluster}';

-- +modhouse down
-- +modhouse allow non_idempotent_statement: alone in its file, checked before a re-run
EXCHANGE TABLES raw_orders_new AND raw_orders ON CLUSTER '{cluster}';
