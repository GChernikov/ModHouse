-- Orders get a status; the enriched view exposes it.
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new' AFTER amount;

CREATE OR REPLACE VIEW orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('customers_dict', 'name', o.customer_id) AS customer_name,
    dictGet('customers_dict', 'country', o.customer_id) AS country
FROM orders AS o;

-- +goose Down
CREATE OR REPLACE VIEW orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.customer_id AS customer_id,
    dictGet('customers_dict', 'name', o.customer_id) AS customer_name,
    dictGet('customers_dict', 'country', o.customer_id) AS country
FROM orders AS o;

ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS status;
