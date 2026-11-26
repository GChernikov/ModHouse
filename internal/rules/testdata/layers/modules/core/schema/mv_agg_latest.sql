CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg_latest ON CLUSTER c TO agg_latest (`id` UInt64, `n` UInt64) AS SELECT id, max(n) AS n FROM balances GROUP BY id
