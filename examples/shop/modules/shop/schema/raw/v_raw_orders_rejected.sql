CREATE OR REPLACE VIEW v_raw_orders_rejected ON CLUSTER '{cluster}' AS
SELECT clickhouse_created_date, kafka_partition, kafka_offset, json_message, parse_error
FROM raw_orders
WHERE parse_error != '';
