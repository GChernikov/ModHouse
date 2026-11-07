CREATE MATERIALIZED VIEW IF NOT EXISTS report_mv_daily_revenue ON CLUSTER '{cluster}' TO report_daily_revenue
(
    `day` Date,
    `country` String,
    `revenue` Decimal(38, 2),
    `orders` UInt64
)
AS SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue,
    count() AS orders
FROM orders
GROUP BY
    day,
    country;
