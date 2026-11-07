CREATE TABLE IF NOT EXISTS reports__customer_snapshots ON CLUSTER '{cluster}'
(
    `snapshot_date` Date,
    `customer_id` UInt64,
    `name` String,
    `revenue` Decimal(38, 2),
    `refreshed_at` DateTime
)
ENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/tables/{uuid}', '{replica}', refreshed_at)
ORDER BY (snapshot_date, customer_id)
SETTINGS index_granularity = 8192;
