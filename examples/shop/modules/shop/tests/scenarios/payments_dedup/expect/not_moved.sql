-- The check of assumption c: parsed, not excluded, and not in payments.
SELECT payment_id
FROM v_raw_payments_parsed
WHERE parse_error = '' AND NOT is_deleted AND payment_id NOT IN (SELECT payment_id FROM payments)
ORDER BY payment_id
