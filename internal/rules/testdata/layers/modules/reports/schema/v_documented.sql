CREATE VIEW IF NOT EXISTS v_documented ON CLUSTER c (`id` UInt64 COMMENT 'the order') AS SELECT id FROM payments COMMENT 'Orders paid'
