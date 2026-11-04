CREATE TABLE IF NOT EXISTS orders ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `status` LowCardinality(String) DEFAULT 'new',
    `created_at` DateTime
)
ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/{database}/{table}', '{replica}')
PARTITION BY toYYYYMM(created_at)
ORDER BY (created_at, id)
SETTINGS index_granularity = 8192;
