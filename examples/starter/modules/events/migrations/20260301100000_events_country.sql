-- +modhouse up
-- Events get the country of the user; the view exposes it.
ALTER TABLE events ADD COLUMN IF NOT EXISTS country LowCardinality(String) DEFAULT '' AFTER user_id;

CREATE OR REPLACE VIEW v_events AS
SELECT event_time, user_id, country, name
FROM events
WHERE user_id != 0;

-- +modhouse down
CREATE OR REPLACE VIEW v_events AS
SELECT event_time, user_id, name
FROM events
WHERE user_id != 0;

ALTER TABLE events DROP COLUMN IF EXISTS country;
