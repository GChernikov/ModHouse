-- Orders arrive as messages: raw_order_v1_event, then orders (mv_orders), then the daily revenue.
INSERT INTO raw_order_v1_event (json_message) VALUES
    ('{"id": 10, "customer_id": 1, "amount": 12.5, "created_at": "2026-01-05 10:00:00"}'),
    ('{"id": 11, "customer_id": 2, "amount": 30, "created_at": "2026-01-05 11:00:00"}'),
    ('{"id": 12, "customer_id": 2, "amount": 40, "created_at": "2026-01-06 09:30:00"}');
