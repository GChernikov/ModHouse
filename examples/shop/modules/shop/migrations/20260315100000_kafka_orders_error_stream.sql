-- +modhouse up
-- A message that was no JSON stopped the stream: in the default error mode the Kafka
-- engine stops at a message its format cannot read, until someone moves the offset past
-- it, and the message is lost. In mode stream it comes on as a row with its text in
-- _raw_message and the error in _error: raw_orders keeps it, rejected (parse_error).
-- A number of broken messages to skip would drop them, kept nowhere (rule stream_errors).
-- The Kafka engine has no MODIFY SETTING: the table and its MV are recreated, the MV
-- first; kafka_group_name stays, so consumption continues from the committed offsets.
DROP TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}' SYNC;

-- +modhouse allow destructive_change: a Kafka table keeps no rows, the messages stay in the broker
DROP TABLE IF EXISTS kafka_orders ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString', kafka_handle_error_mode = 'stream';

-- _error is String of Kafka, empty for a good message.
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}' TO raw_orders AS
SELECT
    if(_error = '', json_message, _raw_message) AS json_message,
    _error AS kafka_error,
    _partition AS kafka_partition,
    _offset AS kafka_offset,
    _timestamp AS kafka_timestamp
FROM kafka_orders;

-- +modhouse down
DROP TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}' SYNC;

DROP TABLE IF EXISTS kafka_orders ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString';

CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}' TO raw_orders AS
SELECT
    json_message,
    _partition AS kafka_partition,
    _offset AS kafka_offset,
    _timestamp AS kafka_timestamp
FROM kafka_orders;
