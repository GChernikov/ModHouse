CREATE TABLE IF NOT EXISTS modhouse_versions ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
