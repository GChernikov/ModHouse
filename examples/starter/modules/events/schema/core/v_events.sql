CREATE OR REPLACE VIEW v_events AS
SELECT event_time, user_id, country, name
FROM events
WHERE user_id != 0;
