-- +goose Up
INSERT INTO orders (id, amount, created_at) VALUES (1, 10.00, '2026-01-01 00:00:00');

-- +goose Down
ALTER TABLE orders DELETE WHERE id = 1;
