-- +modhouse up
-- Orders per day, for a dashboard (dropped again by 20260415100000).
CREATE OR REPLACE VIEW v_orders_daily ON CLUSTER '{cluster}' AS
SELECT toDate(created_at) AS day, count() AS orders
FROM raw_orders
GROUP BY day;

-- +modhouse down
DROP VIEW IF EXISTS v_orders_daily ON CLUSTER '{cluster}' SYNC;
