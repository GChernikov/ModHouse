CREATE OR REPLACE VIEW v_raw_payments_rejected ON CLUSTER '{cluster}' AS
SELECT clickhouse_created_date, kafka_partition, kafka_offset, json_message, parse_error
FROM v_raw_payments_parsed
WHERE parse_error != '';
