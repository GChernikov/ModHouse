CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders ON CLUSTER '{cluster}' TO orders AS
SELECT
    assumeNotNull(id) AS id,
    assumeNotNull(customer_id) AS customer_id,
    assumeNotNull(amount) AS amount,
    assumeNotNull(created_at) AS created_at
FROM raw_orders
WHERE parse_error = '';
