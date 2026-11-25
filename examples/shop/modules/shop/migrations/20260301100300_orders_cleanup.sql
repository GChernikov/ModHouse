-- +modhouse up
-- The old table goes, the stream resumes.
-- +modhouse allow destructive_change: the old table holds a copy of raw_orders
DROP TABLE IF EXISTS raw_orders_new ON CLUSTER '{cluster}' SYNC;

ATTACH TABLE IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}';

-- +modhouse down
-- The old table again, as a copy of the current one: the exchange of its Down swaps
-- them back with every row.
DETACH TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}';

CREATE TABLE IF NOT EXISTS raw_orders_new ON CLUSTER '{cluster}'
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
ORDER BY (created_at, id);

TRUNCATE TABLE IF EXISTS raw_orders_new ON CLUSTER '{cluster}';

-- +modhouse allow non_idempotent_statement: the table is truncated above
INSERT INTO raw_orders_new SELECT * FROM raw_orders;
