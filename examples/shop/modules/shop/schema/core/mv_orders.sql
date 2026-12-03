-- Parses the messages of raw_order_v1_event: JSONExtract into Nullable, so that a missing
-- field or a wrong type is NULL, never a silent 0. A message that does not parse is not
-- written: it stays in raw_order_v1_event only. The check of the fields is inside the
-- subquery: outside, WHERE would see the aliases of SELECT (assumeNotNull(id) AS id),
-- never NULL, and let every message through.
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders ON CLUSTER '{cluster}' TO orders AS
SELECT
    assumeNotNull(id) AS id,
    assumeNotNull(customer_id) AS customer_id,
    assumeNotNull(amount) AS amount,
    assumeNotNull(created_at) AS created_at
FROM
(
    SELECT
        JSONExtract(json_message, 'id', 'Nullable(UInt64)') AS id,
        JSONExtract(json_message, 'customer_id', 'Nullable(UInt64)') AS customer_id,
        JSONExtract(json_message, 'amount', 'Nullable(Decimal(18, 2))') AS amount,
        JSONExtract(json_message, 'created_at', 'Nullable(DateTime)') AS created_at
    FROM raw_order_v1_event
    WHERE kafka_error = '' AND id IS NOT NULL AND customer_id IS NOT NULL AND amount IS NOT NULL
        AND created_at IS NOT NULL
);
