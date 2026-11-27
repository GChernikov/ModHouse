CREATE TABLE IF NOT EXISTS payments ON CLUSTER '{cluster}'
(
    `payment_id` UInt64,
    `order_id` UInt64,
    `method` LowCardinality(String),
    `amount` Decimal(18, 2),
    `paid_at` DateTime,
    `clickhouse_created_date` DateTime,
    `clickhouse_moved_date` DateTime DEFAULT now(),
    INDEX clickhouse_created_date_idx clickhouse_created_date TYPE minmax GRANULARITY 1
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(paid_at)
ORDER BY (order_id, paid_at);
