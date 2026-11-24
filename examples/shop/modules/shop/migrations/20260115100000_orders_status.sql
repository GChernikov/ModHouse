-- +modhouse up
-- Orders get a status; the enriched view exposes it.
ALTER TABLE raw_orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new' AFTER amount;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('dict_customers', 'country', o.customer_id) AS country
FROM raw_orders AS o;

-- +modhouse down
CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.customer_id AS customer_id,
    dictGet('dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('dict_customers', 'country', o.customer_id) AS country
FROM raw_orders AS o;

ALTER TABLE raw_orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS status;
