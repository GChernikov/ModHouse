-- +modhouse up
-- Snapshots every hour. A refreshable view lives on one replica, the one modhouse
-- connects to: no ON CLUSTER. The mode is repeated, APPEND cannot be added or removed.
ALTER TABLE reports__rmv_customer_snapshots MODIFY REFRESH EVERY 1 HOUR APPEND;

-- +modhouse down
ALTER TABLE reports__rmv_customer_snapshots MODIFY REFRESH EVERY 1 DAY APPEND;
