CREATE TABLE IF NOT EXISTS raw_payment_v1_event ON CLUSTER '{cluster}'
(
    `json_message` String,
    `kafka_error` String DEFAULT '',
    `kafka_partition` UInt64,
    `kafka_offset` UInt64,
    `kafka_timestamp` Nullable(DateTime),
    `clickhouse_created_date` DateTime DEFAULT now(),
    `is_deleted` Bool DEFAULT false
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(clickhouse_created_date)
ORDER BY clickhouse_created_date;
