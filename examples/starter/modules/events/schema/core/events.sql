CREATE TABLE IF NOT EXISTS events
(
    `event_time` DateTime,
    `user_id` UInt64,
    `country` LowCardinality(String) DEFAULT '',
    `name` LowCardinality(String)
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(event_time)
ORDER BY (event_time, user_id)
SETTINGS index_granularity = 8192;
