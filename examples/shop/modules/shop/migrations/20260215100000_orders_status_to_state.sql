-- +modhouse up
-- status becomes state. ClickHouse does not change the views that read the old name:
-- the enriched view is recreated in the same migration.
ALTER TABLE raw_orders ON CLUSTER '{cluster}' RENAME COLUMN IF EXISTS status TO state;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.state AS state,
    o.customer_id AS customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('${CH_DB}.dict_customers', 'country', o.customer_id) AS country
FROM raw_orders AS o;

-- +modhouse down
ALTER TABLE raw_orders ON CLUSTER '{cluster}' RENAME COLUMN IF EXISTS state TO status;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('${CH_DB}.dict_customers', 'country', o.customer_id) AS country
FROM raw_orders AS o;
