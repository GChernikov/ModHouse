-- +goose Up
CREATE TABLE orders (id UInt64, amount Decimal(18, 2), created_at DateTime) ENGINE = MergeTree ORDER BY id;

-- +goose Down
DROP TABLE orders;
