-- Order 12 was delivered twice: an MV keeps duplicates (the payments deduplicate).
SELECT count() FROM v_orders_enriched
