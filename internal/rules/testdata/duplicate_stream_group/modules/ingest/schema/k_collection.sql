CREATE TABLE IF NOT EXISTS k_collection ON CLUSTER '{cluster}' (a String) ENGINE = Kafka(kafka_orders);
