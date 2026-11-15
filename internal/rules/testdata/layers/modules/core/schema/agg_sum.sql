CREATE TABLE IF NOT EXISTS agg_sum ON CLUSTER c (`id` UInt64, `n` UInt64) ENGINE = SummingMergeTree ORDER BY id
