CREATE TABLE IF NOT EXISTS orders@on (id UInt64, amount Decimal(18, 2)) ENGINE = @replicated(orders) ORDER BY id
