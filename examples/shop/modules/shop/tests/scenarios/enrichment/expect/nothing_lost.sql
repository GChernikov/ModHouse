-- No message is lost: each is in orders or among the rejected.
SELECT (SELECT count() FROM orders) + (SELECT count() FROM v_raw_orders_rejected) = (SELECT count() FROM raw_orders)
    AS nothing_lost
