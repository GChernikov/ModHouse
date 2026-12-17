-- +goose Up
CREATE VIEW orders_by_status AS SELECT status, count() AS n FROM orders GROUP BY status;

-- +goose Down
DROP VIEW orders_by_status;
