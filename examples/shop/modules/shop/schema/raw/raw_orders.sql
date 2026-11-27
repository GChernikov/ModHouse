CREATE TABLE IF NOT EXISTS raw_orders ON CLUSTER '{cluster}'
(
    `json_message` String,
    `kafka_error` String DEFAULT '',
    `kafka_partition` UInt64,
    `kafka_offset` UInt64,
    `kafka_timestamp` Nullable(DateTime),
    `clickhouse_created_date` DateTime DEFAULT now(),
    `id` Nullable(UInt64) MATERIALIZED JSONExtract(json_message, 'id', 'Nullable(UInt64)'),
    `customer_id` Nullable(UInt64) MATERIALIZED JSONExtract(json_message, 'customer_id', 'Nullable(UInt64)'),
    `amount` Nullable(Decimal(18, 2)) MATERIALIZED JSONExtract(json_message, 'amount', 'Nullable(Decimal(18, 2))'),
    `created_at` Nullable(DateTime) MATERIALIZED JSONExtract(json_message, 'created_at', 'Nullable(DateTime)'),
    `parse_error` String MATERIALIZED multiIf(kafka_error != '', kafka_error, NOT isValidJSON(json_message), 'not valid JSON', id IS NULL, 'id: missing or not UInt64', customer_id IS NULL, 'customer_id: missing or not UInt64', amount IS NULL, 'amount: missing or not a decimal', created_at IS NULL, 'created_at: missing or not a DateTime', '')
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(clickhouse_created_date)
ORDER BY clickhouse_created_date;
