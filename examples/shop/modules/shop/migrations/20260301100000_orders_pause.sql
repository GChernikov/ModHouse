-- +modhouse up
-- orders gets a new ORDER BY, which needs a new table (20260301100000-100300).
-- First the stream pauses: messages wait in the broker until its MV is attached again.
-- The view of the Kafka table pauses, not mv_orders: a message written into
-- raw_order_v1_event while mv_orders is detached would never reach orders.
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- +modhouse down
ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';
