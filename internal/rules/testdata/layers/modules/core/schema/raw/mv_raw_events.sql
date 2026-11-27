CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_events ON CLUSTER c TO raw_events (`id` UInt64, `ts` DateTime) AS SELECT id, ts FROM kafka_events
