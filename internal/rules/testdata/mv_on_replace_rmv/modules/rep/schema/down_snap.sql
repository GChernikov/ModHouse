CREATE TABLE IF NOT EXISTS down_snap ON CLUSTER '{cluster}' (n UInt64) ENGINE = MergeTree ORDER BY n;
