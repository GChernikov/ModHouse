CREATE MATERIALIZED VIEW IF NOT EXISTS orders_mv@on TO orders_total AS SELECT id, amount FROM orders
