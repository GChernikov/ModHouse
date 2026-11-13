CREATE MATERIALIZED VIEW IF NOT EXISTS orders_queue_mv@on TO orders AS SELECT id, amount FROM orders_queue
