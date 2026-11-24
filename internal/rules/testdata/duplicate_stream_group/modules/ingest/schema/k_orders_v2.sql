CREATE TABLE IF NOT EXISTS k_orders_v2 ON CLUSTER '{cluster}' (a String) ENGINE = Kafka('kafka:9092', 'payments', 'g', 'JSONEachRow');
