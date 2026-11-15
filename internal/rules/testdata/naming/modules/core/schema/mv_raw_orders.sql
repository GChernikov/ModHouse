CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER c TO orders_landing AS SELECT id FROM kafka_orders
