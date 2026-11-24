CREATE TABLE IF NOT EXISTS down_app ON CLUSTER '{cluster}' (n UInt64) ENGINE = MergeTree ORDER BY n;
