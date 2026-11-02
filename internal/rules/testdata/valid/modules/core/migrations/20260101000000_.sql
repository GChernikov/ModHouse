-- +goose Up
ALTER TABLE core_users ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS a String,
    DROP COLUMN IF EXISTS b,
    MODIFY COLUMN c String;
-- +goose Down
ALTER TABLE core_users ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS a;
