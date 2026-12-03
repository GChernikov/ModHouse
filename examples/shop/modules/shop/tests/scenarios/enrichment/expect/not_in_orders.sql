-- Every message is kept in raw; those that did not parse are only there: 13 has no
-- amount, x14 is no number, 15 is no JSON, the last one the Kafka engine could not read.
WITH JSONExtract(json_message, 'id', 'Nullable(UInt64)') AS message_id
SELECT kafka_offset
FROM raw_order_v1_event
WHERE message_id IS NULL OR message_id NOT IN (SELECT id FROM orders)
ORDER BY kafka_offset
