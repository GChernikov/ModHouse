CREATE MATERIALIZED VIEW IF NOT EXISTS mv_warehouse_b ON CLUSTER c TO warehouse (`id` UInt64) AS SELECT id FROM raw_orders
