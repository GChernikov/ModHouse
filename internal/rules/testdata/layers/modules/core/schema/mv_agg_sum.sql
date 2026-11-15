CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg_sum ON CLUSTER c TO agg_sum (`id` UInt64, `n` UInt64) AS SELECT id, count() AS n FROM warehouse GROUP BY id
