SELECT payment_id, order_id, method, amount, clickhouse_created_date
FROM payments
ORDER BY clickhouse_created_date, payment_id
