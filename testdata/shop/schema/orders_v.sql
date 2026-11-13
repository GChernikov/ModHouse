CREATE OR REPLACE VIEW orders_v@on AS SELECT id, amount FROM orders WHERE amount > 0
