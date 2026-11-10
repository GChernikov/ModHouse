CREATE MATERIALIZED VIEW IF NOT EXISTS mv_events_report ON CLUSTER '{cluster}' TO raw AS SELECT id FROM events;
