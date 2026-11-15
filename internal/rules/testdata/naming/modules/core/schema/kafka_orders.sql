CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER c (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_format = 'JSONEachRow'
