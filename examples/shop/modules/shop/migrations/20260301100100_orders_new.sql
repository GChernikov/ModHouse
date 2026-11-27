-- +modhouse up
-- The new table, filled from the old one; truncated first, so that a re-run copies once.
CREATE TABLE IF NOT EXISTS orders_new ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `amount_cents` UInt64 DEFAULT toUInt64(amount * 100),
    `state` LowCardinality(String) DEFAULT 'new',
    `created_at` DateTime,
    INDEX idx_customer customer_id TYPE bloom_filter GRANULARITY 4
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(created_at)
ORDER BY (customer_id, created_at, id);

-- +modhouse allow destructive_change: the new table holds only what this file copies
TRUNCATE TABLE IF EXISTS orders_new ON CLUSTER '{cluster}';

-- +modhouse allow non_idempotent_statement: the table is truncated above
INSERT INTO orders_new SELECT * FROM orders;

-- +modhouse down
DROP TABLE IF EXISTS orders_new ON CLUSTER '{cluster}' SYNC;
