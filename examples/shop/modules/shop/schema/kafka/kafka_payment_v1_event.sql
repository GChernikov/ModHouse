CREATE TABLE IF NOT EXISTS kafka_payment_v1_event ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}payment_v1_event',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString', kafka_handle_error_mode = 'stream';
