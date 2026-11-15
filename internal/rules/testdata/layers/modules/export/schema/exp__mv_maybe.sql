CREATE MATERIALIZED VIEW IF NOT EXISTS exp__mv_maybe ON CLUSTER c TO exp__kafka_maybe (`id` UInt64) AS SELECT id FROM exp__snap
