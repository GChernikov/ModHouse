CREATE TABLE IF NOT EXISTS nats_events ON CLUSTER c (id UInt64) ENGINE = NATS SETTINGS nats_url = 'nats:4222', nats_subjects = 'events', nats_format = 'JSONEachRow'
