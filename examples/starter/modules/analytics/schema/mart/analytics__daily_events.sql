CREATE TABLE IF NOT EXISTS analytics__daily_events
(
    `day` Date COMMENT 'the day of the events, UTC',
    `name` LowCardinality(String) COMMENT 'the name of the event',
    `total` UInt64 COMMENT 'the number of events'
)
ENGINE = SummingMergeTree
ORDER BY (day, name)
COMMENT 'Events per day and name, for the reports';
