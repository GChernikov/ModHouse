CREATE TABLE IF NOT EXISTS orders_total@on (id UInt64, amount Decimal(18, 2)) ENGINE = SummingMergeTree ORDER BY id
