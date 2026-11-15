CREATE MATERIALIZED VIEW IF NOT EXISTS mv_warehouse_a ON CLUSTER c TO warehouse (`id` UInt64) AS SELECT id FROM orders_history
