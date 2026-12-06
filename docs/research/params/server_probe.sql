-- How the server keeps the values a placeholder may stand for: run by run_probe.sh on
-- each release; every SHOW CREATE is printed after a marker line.
DROP DATABASE IF EXISTS probe SYNC;
CREATE DATABASE probe;
USE probe;

-- 1. MergeTree settings: order, a number written as a string, a bool, a float.
CREATE TABLE s1 (id UInt64, d Date) ENGINE = MergeTree ORDER BY id
  SETTINGS parts_to_throw_insert = '300', ttl_only_drop_parts = true, storage_policy = 'default',
  merge_with_ttl_timeout = 3600, min_bytes_for_wide_part = 0;
SELECT '#1 settings'; SHOW CREATE TABLE s1 FORMAT TSVRaw;
ALTER TABLE s1 MODIFY SETTING parts_to_throw_insert = 400;
SELECT '#1a modify setting'; SHOW CREATE TABLE s1 FORMAT TSVRaw;
ALTER TABLE s1 MODIFY SETTING parts_to_delay_insert = '150';
SELECT '#1b new setting by ALTER, as a string'; SHOW CREATE TABLE s1 FORMAT TSVRaw;
ALTER TABLE s1 RESET SETTING parts_to_throw_insert;
SELECT '#1c reset setting'; SHOW CREATE TABLE s1 FORMAT TSVRaw;
ALTER TABLE s1 MODIFY SETTING parts_to_delay_insert = 150;
SELECT '#1d same value again, as a number'; SHOW CREATE TABLE s1 FORMAT TSVRaw;

-- 2. TTL, INTERVAL, CODEC, COMMENT, DEFAULT: code positions.
CREATE TABLE t2 (id UInt64, d Date TTL d + INTERVAL 30 DAY, s String DEFAULT 'x' COMMENT 'c ''q''' CODEC(ZSTD(3)))
  ENGINE = MergeTree ORDER BY id TTL d + INTERVAL 1 MONTH DELETE COMMENT 'table x';
SELECT '#2 code positions'; SHOW CREATE TABLE t2 FORMAT TSVRaw;
ALTER TABLE t2 MODIFY TTL d + INTERVAL 2 MONTH;
SELECT '#2a modify ttl'; SHOW CREATE TABLE t2 FORMAT TSVRaw;
ALTER TABLE t2 MODIFY COLUMN s DEFAULT 'y';
SELECT '#2b modify column default only'; SHOW CREATE TABLE t2 FORMAT TSVRaw;
ALTER TABLE t2 MODIFY COMMENT 'table y';
SELECT '#2c modify comment'; SHOW CREATE TABLE t2 FORMAT TSVRaw;
ALTER TABLE t2 ADD COLUMN IF NOT EXISTS s String DEFAULT 'z';
SELECT '#2d add column if not exists, existing'; SHOW CREATE TABLE t2 FORMAT TSVRaw;
ALTER TABLE t2 REMOVE TTL;
SELECT '#2e remove ttl'; SHOW CREATE TABLE t2 FORMAT TSVRaw;

-- 3. Kafka: positional arguments and settings, a number as a string, secrets.
CREATE TABLE k3 (s String) ENGINE = Kafka('broker-a:9092,broker-b:9092', 'topic_x', 'group_x', 'JSONEachRow');
SELECT '#3 kafka positional'; SHOW CREATE TABLE k3 FORMAT TSVRaw;
CREATE TABLE k3s (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'broker-a:9092', kafka_topic_list = 'same',
  kafka_group_name = 'same', kafka_format = 'JSONEachRow', kafka_num_consumers = '1',
  kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'user_x', kafka_sasl_password = 'secret_x',
  kafka_security_protocol = 'sasl_plaintext';
SELECT '#3a kafka settings'; SHOW CREATE TABLE k3s FORMAT TSVRaw;

-- 4. Dictionary source with credentials, a port as a string, a query.
CREATE TABLE src4 (id UInt64, v String) ENGINE = MergeTree ORDER BY id;
CREATE DICTIONARY d4 (id UInt64, v String DEFAULT 'dflt') PRIMARY KEY id
  SOURCE(CLICKHOUSE(HOST 'localhost' PORT '9000' USER 'default' PASSWORD 'pw_x' DB 'probe' QUERY 'SELECT id, v FROM probe.src4 WHERE v != ''x'''))
  LIFETIME(MIN 0 MAX 300) LAYOUT(HASHED());
SELECT '#4 dictionary'; SHOW CREATE DICTIONARY d4 FORMAT TSVRaw;
SELECT '#4a system.dictionaries.source'; SELECT source FROM system.dictionaries WHERE database = 'probe' AND name = 'd4' FORMAT TSVRaw;

-- 5. URL / S3 / MySQL / PostgreSQL credentials: which the server hides.
CREATE TABLE u5 (s String) ENGINE = URL('http://user_x:pass_x@host-x:8080/data.csv', CSV);
SELECT '#5 url'; SHOW CREATE TABLE u5 FORMAT TSVRaw;
CREATE TABLE s5 (s String) ENGINE = S3('https://bucket-x.s3.amazonaws.com/path/*.csv', 'AKIAKEYX', 'secretkey_x', 'CSV');
SELECT '#5a s3'; SHOW CREATE TABLE s5 FORMAT TSVRaw;
CREATE TABLE m5 (id UInt64) ENGINE = MySQL('mysql-x:3306', 'db_x', 'table_x', 'user_x', 'pass_x');
SELECT '#5b mysql'; SHOW CREATE TABLE m5 FORMAT TSVRaw;
CREATE TABLE p5 (id UInt64) ENGINE = PostgreSQL('pg-x:5432', 'db_x', 'table_x', 'user_x', 'pass_x');
SELECT '#5c postgresql'; SHOW CREATE TABLE p5 FORMAT TSVRaw;

-- 6. Distributed, a database evaluated at CREATE, cluster macros.
CREATE TABLE dist6 AS src4 ENGINE = Distributed('default', currentDatabase(), 'src4', rand());
SELECT '#6 distributed'; SHOW CREATE TABLE dist6 FORMAT TSVRaw;

-- 7. Escaping: a quote, a backslash, a dollar-brace, a newline in a value.
CREATE TABLE e7 (id UInt64, a String DEFAULT 'it''s', b String DEFAULT 'back\\slash', c String DEFAULT '${notavar}', n String DEFAULT 'line1\nline2')
  ENGINE = MergeTree ORDER BY id;
SELECT '#7 escaping'; SHOW CREATE TABLE e7 FORMAT TSVRaw;

-- 8. Equal values in different places, and a value equal to a literal.
CREATE TABLE q8 (id UInt64, a String DEFAULT 'same', b String DEFAULT 'same') ENGINE = MergeTree ORDER BY id
  SETTINGS parts_to_throw_insert = 300, parts_to_delay_insert = 300;
SELECT '#8 equal values'; SHOW CREATE TABLE q8 FORMAT TSVRaw;

-- 9. RENAME, EXCHANGE, CREATE AS, DETACH / ATTACH.
CREATE TABLE r9 (id UInt64, a String DEFAULT 'r') ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 301;
CREATE TABLE x9 (id UInt64, a String DEFAULT 'x') ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 302;
EXCHANGE TABLES r9 AND x9;
SELECT '#9 exchange: r9 after'; SHOW CREATE TABLE r9 FORMAT TSVRaw;
CREATE TABLE c9 AS r9;
SELECT '#9a create as'; SHOW CREATE TABLE c9 FORMAT TSVRaw;
DETACH TABLE c9;
ATTACH TABLE c9;
SELECT '#9b detach attach'; SHOW CREATE TABLE c9 FORMAT TSVRaw;

-- 10. Named collection: the object names it, the values live elsewhere.
DROP NAMED COLLECTION IF EXISTS probe_kafka;
CREATE NAMED COLLECTION probe_kafka AS kafka_broker_list = 'broker-a:9092', kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow';
CREATE TABLE nc10 (s String) ENGINE = Kafka(probe_kafka) SETTINGS kafka_num_consumers = 1;
SELECT '#10 named collection'; SHOW CREATE TABLE nc10 FORMAT TSVRaw;
DROP TABLE nc10 SYNC;
DROP NAMED COLLECTION probe_kafka;

-- 11. The formatter: the order of column clauses, a float setting, a number in a string.
SELECT '#11 formatQuery of a statement'; SELECT formatQuerySingleLine('CREATE TABLE f (s String DEFAULT \'x\' CODEC(ZSTD(3)) COMMENT \'c\') ENGINE = MergeTree ORDER BY s SETTINGS ratio_of_defaults_for_sparse_serialization = 0.950, parts_to_throw_insert = \'300\'') FORMAT TSVRaw;
CREATE TABLE f11 (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS ratio_of_defaults_for_sparse_serialization = 0.950;
SELECT '#11a float setting'; SHOW CREATE TABLE f11 FORMAT TSVRaw;
ALTER TABLE k3s MODIFY SETTING kafka_num_consumers = 2;
SELECT '#11b kafka modify setting'; SHOW CREATE TABLE k3s FORMAT TSVRaw;

-- 12. Parameterised view and a call of it.
CREATE VIEW pv12 AS SELECT id FROM src4 WHERE v = {p:String};
CREATE VIEW call12 AS SELECT id FROM pv12(p = 'secret_arg');
SELECT '#12 view arg'; SHOW CREATE TABLE call12 FORMAT TSVRaw;

-- 13. Refreshable view: the schedule as a code position.
CREATE MATERIALIZED VIEW rmv13 REFRESH EVERY 15 MINUTE OFFSET 2 MINUTE (id UInt64) ENGINE = MergeTree ORDER BY id EMPTY AS SELECT id FROM src4;
SELECT '#13 rmv'; SHOW CREATE TABLE rmv13 FORMAT TSVRaw;
ALTER TABLE rmv13 MODIFY REFRESH EVERY 30 MINUTE;
SELECT '#13a modify refresh'; SHOW CREATE TABLE rmv13 FORMAT TSVRaw;

-- 14. Can a privileged user read the hidden values back?
SELECT '#14 display secrets'; SHOW CREATE TABLE k3s SETTINGS format_display_secrets_in_show_and_select = 1 FORMAT TSVRaw;

-- 15. ALTER of a column: which clauses a command keeps (the slots it writes).
CREATE TABLE a15 (id UInt64, d Date, c String DEFAULT 'd1' COMMENT 'k1' CODEC(ZSTD(1)) TTL d + INTERVAL 1 DAY, e String DEFAULT 'e1')
  ENGINE = MergeTree ORDER BY id;
ALTER TABLE a15 MODIFY COLUMN c String;
SELECT '#15a modify column: the type only'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY COLUMN c COMMENT 'k2';
SELECT '#15b modify column: the comment only'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 COMMENT COLUMN c 'k3';
SELECT '#15c comment column'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY COLUMN c REMOVE DEFAULT;
SELECT '#15d remove default'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY COLUMN c DEFAULT 'd2';
SELECT '#15e default only'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY COLUMN IF EXISTS missing String DEFAULT 'zz';
SELECT '#15f modify column if exists, missing'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY COLUMN e String DEFAULT 'e2' AFTER id;
SELECT '#15g modify column with AFTER'; SHOW CREATE TABLE a15 FORMAT TSVRaw;
ALTER TABLE a15 MODIFY SETTING parts_to_throw_insert = 500, parts_to_delay_insert = 400;
ALTER TABLE a15 RESET SETTING parts_to_throw_insert, parts_to_delay_insert;
SELECT '#15h modify then reset two settings'; SHOW CREATE TABLE a15 FORMAT TSVRaw;

DROP DATABASE probe SYNC;
