-- +modhouse up
-- The daily revenue counts orders too: a new column, then the view again with the new
-- query. Rows written before the change have orders = 0.
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS orders UInt64 AFTER revenue;

-- While the view is re-created, inserts into orders would pass it by. The stream that
-- fills orders pauses (a view of module shop: detached and attached back here, it is a
-- pause, not a change of it): its messages wait in the broker.
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- SYNC: a view dropped without it and created again under its name can be left firing
-- on nothing.
DROP VIEW IF EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}' SYNC;

-- Inside ON CLUSTER DDL the dictionary name is qualified: the DDL worker has no current
-- database.
CREATE MATERIALIZED VIEW IF NOT EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}'
TO reports__daily_revenue AS
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue,
    count() AS orders
FROM orders
GROUP BY day, country;

ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- +modhouse down
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

DROP VIEW IF EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}' SYNC;

CREATE MATERIALIZED VIEW IF NOT EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}'
TO reports__daily_revenue AS
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue
FROM orders
GROUP BY day, country;

ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- The old view writes no orders any more: the column goes last.
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS orders;
