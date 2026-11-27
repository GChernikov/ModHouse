CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());
