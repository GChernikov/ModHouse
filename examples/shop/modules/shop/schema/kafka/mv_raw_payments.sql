CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_payments ON CLUSTER '{cluster}' TO raw_payments AS
SELECT
    if(_error = '', json_message, _raw_message) AS json_message,
    _error AS kafka_error,
    _partition AS kafka_partition,
    _offset AS kafka_offset,
    _timestamp AS kafka_timestamp
FROM kafka_payments;
