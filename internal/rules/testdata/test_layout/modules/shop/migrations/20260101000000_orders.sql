CREATE TABLE IF NOT EXISTS orders ON CLUSTER '{cluster}' (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id;
