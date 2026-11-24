SELECT 'PASSWORD ''[HIDDEN]''';
-- PASSWORD '[HIDDEN]'
SELECT 1;
CREATE TABLE IF NOT EXISTS shop_k ON CLUSTER '{cluster}' (a UInt8) ENGINE = Kafka
SETTINGS kafka_broker_list = 'k:9092', kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow',
  kafka_sasl_password = '[HIDDEN]';
CREATE TABLE IF NOT EXISTS shop_u ON CLUSTER '{cluster}' (a UInt8) ENGINE = URL('https://[HIDDEN]@host/x', CSV)
;
ALTER TABLE shop_k ON CLUSTER '{cluster}' MODIFY SETTING kafka_sasl_password = '[HIDDEN]'
