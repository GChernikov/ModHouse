CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders_history ON CLUSTER c TO orders_history (`id` UInt64) AS SELECT id FROM raw_orders WHERE id NOT IN (SELECT id FROM orders_history)
