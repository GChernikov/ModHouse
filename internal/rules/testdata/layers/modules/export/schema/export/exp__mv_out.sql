CREATE MATERIALIZED VIEW IF NOT EXISTS exp__mv_out ON CLUSTER c TO exp__kafka_out (`id` UInt64) AS SELECT id FROM exp__snap
