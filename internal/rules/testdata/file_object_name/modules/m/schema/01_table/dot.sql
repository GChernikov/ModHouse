CREATE TABLE IF NOT EXISTS `.hidden` ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
