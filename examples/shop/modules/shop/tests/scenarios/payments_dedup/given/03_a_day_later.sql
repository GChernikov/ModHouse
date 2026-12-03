-- Two days later the watermark moves to payment 6; then payment 1 comes again: its first
-- copy is older than the window of checking (1 day), so it is appended (assumption d).
INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"payment_id": 6, "order_id": 16, "payload": {"method": "card", "amount": 10}, "paid_at": "2026-01-04 00:00:00"}', 0, 8, '2026-01-04 00:00:00');

SYSTEM START VIEW rmv_payments;
SYSTEM REFRESH VIEW rmv_payments;
SYSTEM WAIT VIEW rmv_payments;
SYSTEM STOP VIEW rmv_payments;

INSERT INTO raw_payment_v1_event (json_message, kafka_partition, kafka_offset, clickhouse_created_date) VALUES
    ('{"payment_id": 1, "order_id": 10, "payload": {"method": "card", "amount": "12.50"}, "paid_at": "2026-01-02 09:59:00"}', 0, 1, '2026-01-04 01:00:00');

SYSTEM START VIEW rmv_payments;
SYSTEM REFRESH VIEW rmv_payments;
SYSTEM WAIT VIEW rmv_payments;
-- A refresh with nothing new appends nothing.
SYSTEM REFRESH VIEW rmv_payments;
SYSTEM WAIT VIEW rmv_payments;
SYSTEM STOP VIEW rmv_payments;
