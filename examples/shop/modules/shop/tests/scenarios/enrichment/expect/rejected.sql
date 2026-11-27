-- Every message that did not parse is kept, with the reason.
SELECT kafka_offset, parse_error FROM v_raw_orders_rejected ORDER BY kafka_offset
