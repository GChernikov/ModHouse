-- +modhouse up
-- raw_orders gets a new ORDER BY, which needs a new table (20260301100000-100300).
-- First the stream pauses: messages wait in the broker until the MV is attached again.
DETACH TABLE IF EXISTS mv_raw_orders ON CLUSTER '{cluster}';

-- +modhouse down
ATTACH TABLE IF NOT EXISTS mv_raw_orders ON CLUSTER '{cluster}';
