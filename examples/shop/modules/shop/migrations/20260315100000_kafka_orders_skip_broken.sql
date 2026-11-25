-- +modhouse up
-- A broken message no longer stops the stream. The Kafka engine has no MODIFY SETTING:
-- the table and its MV are recreated, the MV first; kafka_group_name stays, so
-- consumption continues from the committed offsets.
DROP TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}' SYNC;

-- +modhouse allow destructive_change: a Kafka table keeps no rows, the messages stay in the broker
DROP TABLE IF EXISTS kafka_orders ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `created_at` DateTime
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow', kafka_skip_broken_messages = 10;

CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}' TO raw_orders AS
SELECT id, customer_id, amount, created_at
FROM kafka_orders;

-- +modhouse down
DROP TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}' SYNC;

DROP TABLE IF EXISTS kafka_orders ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `created_at` DateTime
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow';

CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}' TO raw_orders AS
SELECT id, customer_id, amount, created_at
FROM kafka_orders;
