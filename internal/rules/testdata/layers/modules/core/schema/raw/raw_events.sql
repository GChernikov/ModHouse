CREATE TABLE IF NOT EXISTS raw_events ON CLUSTER c (`id` UInt64, `ts` DateTime) ENGINE = MergeTree ORDER BY id TTL ts + toIntervalDay(3)
