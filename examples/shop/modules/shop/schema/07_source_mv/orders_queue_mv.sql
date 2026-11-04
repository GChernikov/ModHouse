CREATE MATERIALIZED VIEW IF NOT EXISTS orders_queue_mv ON CLUSTER '{cluster}' TO orders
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
FROM orders_queue;
