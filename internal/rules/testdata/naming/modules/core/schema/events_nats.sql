CREATE TABLE IF NOT EXISTS events_nats ON CLUSTER c (id UInt64) ENGINE = NATS SETTINGS nats_url = 'nats:4222', nats_subjects = 'events2', nats_format = 'JSONEachRow'
