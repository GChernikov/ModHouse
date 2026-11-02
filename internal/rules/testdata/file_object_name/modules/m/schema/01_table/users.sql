CREATE TABLE IF NOT EXISTS customers ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
