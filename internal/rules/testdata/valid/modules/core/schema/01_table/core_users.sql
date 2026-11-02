-- CREATE TABLE commented_out
CREATE TABLE IF NOT EXISTS core_users ON CLUSTER '{cluster}' (id UInt64, note String DEFAULT 'CREATE TABLE x') ENGINE = ReplicatedMergeTree ORDER BY id;
