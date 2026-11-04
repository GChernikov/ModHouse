CREATE TABLE IF NOT EXISTS customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` LowCardinality(String),
    `updated_at` DateTime
)
ENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/{database}/{table}', '{replica}', updated_at)
ORDER BY id
SETTINGS index_granularity = 8192;
