-- A daily snapshot of the revenue per customer. A refreshable view is on one replica
-- (modhouse creates it there, without ON CLUSTER); it reads the local orders, so it
-- assumes one shard (the example's cluster). On several shards it would see the orders
-- of its own shard only: read them through a Distributed table, or place it on every
-- shard (replicas: one_per_shard in objects of module.yaml) into a local table each.
CREATE MATERIALIZED VIEW IF NOT EXISTS reports__rmv_customer_snapshots
REFRESH EVERY 1 HOUR APPEND TO reports__customer_snapshots
(
    `snapshot_date` Date,
    `customer_id` UInt64,
    `name` String,
    `revenue` Decimal(38, 2),
    `refreshed_at` DateTime
)
AS SELECT
    today() AS snapshot_date,
    customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', customer_id) AS name,
    sum(amount) AS revenue,
    now() AS refreshed_at
FROM orders
GROUP BY customer_id;
