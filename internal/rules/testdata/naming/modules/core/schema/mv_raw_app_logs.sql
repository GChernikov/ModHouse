CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_app_logs ON CLUSTER c TO raw_app_logs AS SELECT line FROM filelog_app
