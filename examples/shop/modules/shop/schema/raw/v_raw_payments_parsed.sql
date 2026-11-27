CREATE OR REPLACE VIEW v_raw_payments_parsed ON CLUSTER '{cluster}' AS
SELECT
    payment_id,
    order_id,
    method,
    amount,
    paid_at,
    multiIf(kafka_error != '', kafka_error, NOT isValidJSON(json_message), 'not valid JSON',
        payment_id IS NULL, 'payment_id: missing or not UInt64', order_id IS NULL, 'order_id: missing or not UInt64',
        method IS NULL, 'payload.method: missing or not a string', amount IS NULL, 'payload.amount: missing or not a decimal',
        paid_at IS NULL, 'paid_at: missing or not a DateTime', '') AS parse_error,
    clickhouse_created_date,
    is_deleted,
    kafka_partition,
    kafka_offset,
    json_message
FROM
(
    SELECT
        *,
        JSONExtract(json_message, 'payment_id', 'Nullable(UInt64)') AS payment_id,
        JSONExtract(json_message, 'order_id', 'Nullable(UInt64)') AS order_id,
        JSONExtract(json_message, 'payload', 'method', 'Nullable(String)') AS method,
        JSONExtract(json_message, 'payload', 'amount', 'Nullable(Decimal(18, 2))') AS amount,
        JSONExtract(json_message, 'paid_at', 'Nullable(DateTime)') AS paid_at
    FROM raw_payments
);
