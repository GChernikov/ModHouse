CREATE TABLE IF NOT EXISTS kafka_archive ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
