CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `created_at` DateTime,
    `amount` Decimal(18, 2),
    `status` LowCardinality(String),
    `customer_id` UInt64,
    `customer_name` String,
    `country` String
)
AS SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('${CH_DB}.dict_customers', 'country', o.customer_id) AS country
FROM raw_orders AS o;
