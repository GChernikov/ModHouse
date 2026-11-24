-- +modhouse up
ALTER TABLE shop_t ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS z UInt8;
-- +modhouse down
ALTER TABLE shop_t ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS z;
