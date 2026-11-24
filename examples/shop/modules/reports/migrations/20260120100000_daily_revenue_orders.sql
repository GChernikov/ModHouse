-- +modhouse up
-- The daily revenue counts orders too: new column, then the MV query. Rows written
-- before the change have orders = 0. Inside ON CLUSTER DDL the dictionary name is
-- qualified: the DDL worker resolves it without the current database.
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS orders UInt64 AFTER revenue;

ALTER TABLE reports__mv_daily_revenue ON CLUSTER '{cluster}' MODIFY QUERY
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue,
    count() AS orders
FROM raw_orders
GROUP BY day, country;

-- +modhouse down
ALTER TABLE reports__mv_daily_revenue ON CLUSTER '{cluster}' MODIFY QUERY
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue
FROM raw_orders
GROUP BY day, country;

ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS orders;
