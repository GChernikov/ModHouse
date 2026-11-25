CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `created_at` DateTime
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow', kafka_skip_broken_messages = 10;
