CREATE TABLE IF NOT EXISTS analytics__daily_events
(
    `day` Date,
    `name` LowCardinality(String),
    `total` UInt64
)
ENGINE = SummingMergeTree
ORDER BY (day, name);
