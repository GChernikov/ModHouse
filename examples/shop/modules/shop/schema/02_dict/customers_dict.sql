CREATE DICTIONARY IF NOT EXISTS customers_dict ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'))
LIFETIME(MIN 60 MAX 300)
LAYOUT(HASHED());
