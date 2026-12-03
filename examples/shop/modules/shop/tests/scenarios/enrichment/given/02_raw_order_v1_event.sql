-- Messages as mv_raw_order_v1_event writes them from Kafka: the text of each, and the
-- error of the Kafka engine for one its format could not read (error mode stream).
-- mv_orders parses each and writes those that parsed into orders.
-- (25.5 refuses a comment between the rows of VALUES: one INSERT per comment.)
INSERT INTO raw_order_v1_event (json_message, kafka_partition, kafka_offset) VALUES
    ('{"id": 10, "customer_id": 1, "amount": 12.5, "created_at": "2026-01-05 10:00:00"}', 0, 1),
    ('{"id": 11, "customer_id": 2, "amount": 30, "created_at": "2026-01-05 11:00:00"}', 0, 2),
    ('{"id": 12, "customer_id": 3, "amount": 7.25, "created_at": "2026-01-06 09:30:00"}', 0, 3);

-- Delivered again (at least once): raw and orders keep both.
INSERT INTO raw_order_v1_event (json_message, kafka_partition, kafka_offset) VALUES
    ('{"id": 12, "customer_id": 3, "amount": 7.25, "created_at": "2026-01-06 09:30:00"}', 0, 3);

-- Not parsed: kept in raw_order_v1_event only, never in orders with a default value.
INSERT INTO raw_order_v1_event (json_message, kafka_partition, kafka_offset) VALUES
    ('{"id": 13, "customer_id": 1, "created_at": "2026-01-06 10:00:00"}', 0, 4),
    ('{"id": "x14", "customer_id": 1, "amount": 5, "created_at": "2026-01-06 10:00:00"}', 0, 5),
    ('{"id": 15, "customer_id": 1, "amount": }', 0, 6);

INSERT INTO raw_order_v1_event (json_message, kafka_error, kafka_partition, kafka_offset) VALUES
    ('not json', 'JSON object must begin with ''{''', 0, 7);
