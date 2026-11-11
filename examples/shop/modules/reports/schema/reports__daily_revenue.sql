CREATE TABLE IF NOT EXISTS reports__daily_revenue ON CLUSTER '{cluster}'
(
    `day` Date,
    `country` LowCardinality(String),
    `revenue` Decimal(38, 2),
    `orders` UInt64
)
ENGINE = ReplicatedSummingMergeTree
ORDER BY (day, country)
SETTINGS index_granularity = 8192;
