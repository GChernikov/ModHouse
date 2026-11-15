CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER c (`id` UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_format = 'JSONEachRow'
