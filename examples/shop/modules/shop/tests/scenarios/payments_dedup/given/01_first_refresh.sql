-- The refreshable view runs every 10 seconds: the scenario stops it and refreshes it by
-- hand, so that each refresh sees exactly the rows inserted before it (REFRESH of a
-- stopped view does nothing: START, REFRESH, WAIT, STOP). The times of insert are given,
-- as the replica that received each message set them.
SYSTEM STOP VIEW rmv_payments;

-- payments is empty: the first refresh reads from the beginning. Payment 1 is delivered
-- twice within one refresh: LIMIT 1 BY keeps one.
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"payment_id": 1, "order_id": 10, "payload": {"method": "card", "amount": "12.50"}, "paid_at": "2026-01-02 09:59:00"}', 0, 1, '2026-01-02 10:00:00'),
    ('{"payment_id": 1, "order_id": 10, "payload": {"method": "card", "amount": "12.50"}, "paid_at": "2026-01-02 09:59:00"}', 0, 1, '2026-01-02 10:00:00'),
    ('{"payment_id": 2, "order_id": 11, "payload": {"method": "cash", "amount": 30}, "paid_at": "2026-01-02 10:29:00"}', 0, 2, '2026-01-02 10:30:00');

-- Excluded by hand before it was moved.
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date, is_deleted) VALUES
    ('{"payment_id": 3, "order_id": 12, "payload": {"method": "card", "amount": 5}, "paid_at": "2026-01-02 10:31:00"}', 0, 3, '2026-01-02 10:31:00', true);

-- Not parsed: kept in raw_payment_v1_event only, never in payments with a default value.
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"order_id": 13, "payload": {"method": "card", "amount": 5}, "paid_at": "2026-01-02 10:32:00"}', 0, 4, '2026-01-02 10:32:00'),
    ('{"payment_id": 14, "order_id": 13, "payload": {"method": "card", "amount": "abc"}, "paid_at": "2026-01-02 10:33:00"}', 0, 5, '2026-01-02 10:33:00');

INSERT INTO raw_payment_v1_event (json_message, kafka_error, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('not json', 'JSON object must begin with ''{''', 0, 6, '2026-01-02 10:34:00');

SYSTEM START VIEW rmv_payments;
SYSTEM REFRESH VIEW rmv_payments;
SYSTEM WAIT VIEW rmv_payments;
SYSTEM STOP VIEW rmv_payments;
