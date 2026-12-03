-- The check of assumption c: a payment of raw, not excluded, that is not in payments.
-- Payment 4 came too late; payment 14 did not parse (its amount is no number). A message
-- without payment_id, or no JSON, has none to list.
SELECT JSONExtract(json_message, 'payment_id', 'Nullable(UInt64)') AS payment_id
FROM raw_payment_v1_event
WHERE NOT is_deleted AND payment_id NOT IN (SELECT payment_id FROM payments)
ORDER BY payment_id
