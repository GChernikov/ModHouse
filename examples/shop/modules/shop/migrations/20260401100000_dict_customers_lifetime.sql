-- +modhouse up
-- Customers change rarely: the dictionary reloads less often. A dictionary is changed
-- with CREATE OR REPLACE; its QUERY names the table with its database.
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

-- +modhouse down
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'))
LIFETIME(MIN 60 MAX 300)
LAYOUT(HASHED());
