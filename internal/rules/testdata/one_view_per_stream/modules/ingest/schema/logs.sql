CREATE TABLE IF NOT EXISTS logs ON CLUSTER '{cluster}' (id UInt64) ENGINE = FileLog('/var/lib/clickhouse/user_files/logs/', 'JSONEachRow');
