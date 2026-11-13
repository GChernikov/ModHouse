CREATE DICTIONARY IF NOT EXISTS orders_dict@on (id UInt64, amount Decimal(18, 2)) PRIMARY KEY id SOURCE(CLICKHOUSE(DB '${CH_DB}' USER 'default' PASSWORD '${CH_PASSWORD}' QUERY '
    SELECT id, amount
    FROM `${CH_DB}`.orders
')) LIFETIME(300) LAYOUT(HASHED())
