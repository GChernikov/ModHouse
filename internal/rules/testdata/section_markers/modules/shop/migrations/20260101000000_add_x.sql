-- +goose Up
ALTER TABLE shop_t ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS x UInt8;
-- +goose Dwon
ALTER TABLE shop_t ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS x;
