-- +goose Up
ALTER TABLE orders ADD COLUMN status LowCardinality(String) DEFAULT 'new';

-- +goose Down
ALTER TABLE orders DROP COLUMN status;
