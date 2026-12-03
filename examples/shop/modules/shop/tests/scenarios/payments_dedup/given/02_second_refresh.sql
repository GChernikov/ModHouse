-- The watermark is 10:30 (payment 2): the window of reading starts at 09:30, the window
-- of checking at 10:30 of the day before. Payment 2 is delivered again within the window
-- of checking: not appended. Payment 5 is new.
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"payment_id": 2, "order_id": 11, "payload": {"method": "cash", "amount": 30}, "paid_at": "2026-01-02 10:29:00"}', 0, 2, '2026-01-02 11:20:00'),
    ('{"payment_id": 5, "order_id": 15, "payload": {"method": "card", "amount": 9}, "paid_at": "2026-01-02 10:59:00"}', 0, 7, '2026-01-02 11:00:00');

-- Payment 4 reached this replica later than the overlap of 1 hour: never moved
-- (assumption c of rmv_payments; expect/not_moved.sql finds it).
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"payment_id": 4, "order_id": 14, "payload": {"method": "card", "amount": 8}, "paid_at": "2026-01-02 08:59:00"}', 1, 1, '2026-01-02 09:00:00');

SYSTEM START VIEW rmv_payments;
SYSTEM REFRESH VIEW rmv_payments;
SYSTEM WAIT VIEW rmv_payments;
SYSTEM STOP VIEW rmv_payments;
