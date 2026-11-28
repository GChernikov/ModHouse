-- The customers with the highest revenue on a day, for the account managers.
SELECT customer_id, name, revenue
FROM reports__customer_snapshots FINAL
WHERE snapshot_date = {day:Date}
ORDER BY revenue DESC
LIMIT {top:UInt32}
