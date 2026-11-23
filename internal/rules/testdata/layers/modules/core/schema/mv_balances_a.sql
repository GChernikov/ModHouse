CREATE MATERIALIZED VIEW IF NOT EXISTS mv_balances_a ON CLUSTER c TO balances (`id` UInt64) AS SELECT id FROM orders_history
