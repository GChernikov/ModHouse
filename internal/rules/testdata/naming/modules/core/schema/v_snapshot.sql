CREATE TABLE IF NOT EXISTS v_snapshot ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
