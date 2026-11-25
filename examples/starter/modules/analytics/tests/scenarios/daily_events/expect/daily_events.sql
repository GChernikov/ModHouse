-- SummingMergeTree adds rows up on merges only: aggregate when reading.
SELECT day, name, sum(total) AS total
FROM analytics__daily_events
GROUP BY day, name
ORDER BY day, name
