CREATE OR REPLACE VIEW `core_v` ON CLUSTER '{cluster}' AS SELECT * FROM a JOIN b ON cluster = 1;
