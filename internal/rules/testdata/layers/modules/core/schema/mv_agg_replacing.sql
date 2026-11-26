CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg_replacing ON CLUSTER c TO agg_replacing (`id` UInt64, `n` UInt64) AS SELECT id, count() AS n FROM balances GROUP BY id
