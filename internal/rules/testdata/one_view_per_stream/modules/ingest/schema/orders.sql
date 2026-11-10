CREATE TABLE IF NOT EXISTS orders ON CLUSTER '{cluster}' (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_format = 'JSONEachRow';
