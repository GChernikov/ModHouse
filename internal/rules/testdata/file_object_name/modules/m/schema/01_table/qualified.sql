CREATE TABLE IF NOT EXISTS db.qualified ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
