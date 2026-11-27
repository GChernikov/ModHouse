CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString', kafka_handle_error_mode = 'stream';
