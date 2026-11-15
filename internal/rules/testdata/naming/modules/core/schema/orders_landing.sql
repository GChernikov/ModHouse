CREATE TABLE IF NOT EXISTS orders_landing ON CLUSTER c (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id
