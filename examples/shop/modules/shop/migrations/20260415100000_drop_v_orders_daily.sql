-- +modhouse up
-- The dashboard reads reports now: the view goes. Its Down recreates it and loses
-- nothing, a view holds no data; a Down that recreates a dropped table could not bring
-- its rows back, and is better left out.
DROP VIEW IF EXISTS v_orders_daily ON CLUSTER '{cluster}' SYNC;

-- +modhouse down
CREATE OR REPLACE VIEW v_orders_daily ON CLUSTER '{cluster}' AS
SELECT toDate(created_at) AS day, count() AS orders
FROM raw_orders
GROUP BY day;
