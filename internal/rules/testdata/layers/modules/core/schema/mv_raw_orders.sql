CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER c TO raw_orders (`id` UInt64) AS SELECT id FROM kafka_orders
