CREATE MATERIALIZED VIEW IF NOT EXISTS reports__rmv_customer_snapshots
REFRESH EVERY 1 HOUR APPEND TO reports__customer_snapshots
(
    `snapshot_date` Date,
    `customer_id` UInt64,
    `name` String,
    `revenue` Decimal(38, 2),
    `refreshed_at` DateTime
)
AS SELECT
    today() AS snapshot_date,
    customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', customer_id) AS name,
    sum(amount) AS revenue,
    now() AS refreshed_at
FROM raw_orders
GROUP BY customer_id;
