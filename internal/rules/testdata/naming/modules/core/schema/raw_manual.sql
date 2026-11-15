CREATE TABLE IF NOT EXISTS raw_manual ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
