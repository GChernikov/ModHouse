CREATE MATERIALIZED VIEW IF NOT EXISTS mv_kafka_orders ON CLUSTER '{cluster}' TO orders
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `created_at` DateTime
)
AS SELECT
    id,
    customer_id,
    amount,
    created_at
FROM kafka_orders;
