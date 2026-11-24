CREATE TABLE IF NOT EXISTS orders_local ON CLUSTER '{cluster}' (id UInt64) ENGINE = MergeTree ORDER BY id
