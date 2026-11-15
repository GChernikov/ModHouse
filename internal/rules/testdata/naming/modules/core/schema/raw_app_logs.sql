CREATE TABLE IF NOT EXISTS raw_app_logs ON CLUSTER c (line String) ENGINE = ReplicatedMergeTree ORDER BY line
