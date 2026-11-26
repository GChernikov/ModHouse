CREATE TABLE IF NOT EXISTS agg_latest ON CLUSTER c (`id` UInt64, `n` UInt64) ENGINE = ReplacingMergeTree(n) ORDER BY id
