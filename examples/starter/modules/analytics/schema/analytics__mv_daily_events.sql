CREATE MATERIALIZED VIEW IF NOT EXISTS analytics__mv_daily_events TO analytics__daily_events
AS SELECT
    toDate(event_time) AS day,
    name,
    count() AS total
FROM events
GROUP BY day, name;
