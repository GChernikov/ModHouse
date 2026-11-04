CREATE TABLE IF NOT EXISTS report_daily_revenue ON CLUSTER '{cluster}'
(
    `day` Date,
    `country` LowCardinality(String),
    `revenue` Decimal(38, 2),
    `orders` UInt64
)
ENGINE = ReplicatedSummingMergeTree('/clickhouse/{cluster}/{database}/{table}', '{replica}')
ORDER BY (day, country)
SETTINGS index_granularity = 8192;
