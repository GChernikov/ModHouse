CREATE TABLE IF NOT EXISTS orders_history ON CLUSTER c (`id` UInt64) ENGINE = MergeTree ORDER BY id
