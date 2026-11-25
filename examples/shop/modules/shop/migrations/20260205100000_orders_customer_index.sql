-- +modhouse up
-- Orders are looked up by customer: a skip index, materialized for the parts that exist.
ALTER TABLE raw_orders ON CLUSTER '{cluster}'
    ADD INDEX IF NOT EXISTS idx_customer customer_id TYPE bloom_filter GRANULARITY 4;

ALTER TABLE raw_orders ON CLUSTER '{cluster}'
    MATERIALIZE INDEX idx_customer SETTINGS mutations_sync = 2;

-- +modhouse down
ALTER TABLE raw_orders ON CLUSTER '{cluster}' DROP INDEX IF EXISTS idx_customer;
