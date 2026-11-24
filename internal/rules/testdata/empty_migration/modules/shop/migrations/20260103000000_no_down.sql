-- +modhouse up
CREATE TABLE IF NOT EXISTS shop_t ON CLUSTER '{cluster}' (a UInt8) ENGINE = Memory;
-- +modhouse down
