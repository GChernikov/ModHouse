CREATE TABLE IF NOT EXISTS exp__kafka_maybe ON CLUSTER c (`id` UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_format = 'JSONEachRow'
