CREATE TABLE IF NOT EXISTS src ON CLUSTER '{cluster}' (id UInt64, name String) ENGINE = MergeTree ORDER BY id;
