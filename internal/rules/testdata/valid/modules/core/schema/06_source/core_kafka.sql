-- +goose ENVSUB ON
CREATE TABLE IF NOT EXISTS core_kafka ON CLUSTER '{cluster}' (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_format = 'JSONEachRow', note = '$${LITERAL}';
