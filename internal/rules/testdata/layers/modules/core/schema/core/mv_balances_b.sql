CREATE MATERIALIZED VIEW IF NOT EXISTS mv_balances_b ON CLUSTER c TO balances (`id` UInt64) AS SELECT id FROM raw_orders
