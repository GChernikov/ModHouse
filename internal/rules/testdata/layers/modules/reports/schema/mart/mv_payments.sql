CREATE MATERIALIZED VIEW IF NOT EXISTS mv_payments ON CLUSTER c TO payments (`id` UInt64) AS SELECT id FROM orders_history
