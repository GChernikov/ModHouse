-- +goose Up
ALTER TABLE orders ADD COLUMN note String DEFAULT '';

-- +goose Down
ALTER TABLE orders DROP COLUMN note;
