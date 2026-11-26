CREATE TABLE IF NOT EXISTS agg_replacing ON CLUSTER c (`id` UInt64, `n` UInt64) ENGINE = ReplacingMergeTree ORDER BY id
