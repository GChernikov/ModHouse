-- +modhouse up
-- Orders get the amount in cents. A DEFAULT expression computes it for old rows on
-- read; MATERIALIZE COLUMN stores it, mutations_sync = 2 waits for every replica.
ALTER TABLE raw_orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS amount_cents UInt64 DEFAULT toUInt64(amount * 100) AFTER amount;

ALTER TABLE raw_orders ON CLUSTER '{cluster}'
    MATERIALIZE COLUMN amount_cents SETTINGS mutations_sync = 2;

-- +modhouse down
ALTER TABLE raw_orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS amount_cents;
