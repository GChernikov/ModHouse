-- +modhouse up
-- Reference data in schema/: a view over VALUES is in schema.lock and in a fresh
-- install, and cannot duplicate rows. A change is CREATE OR REPLACE in a new migration.
CREATE OR REPLACE VIEW v_order_statuses ON CLUSTER '{cluster}' AS
SELECT * FROM VALUES('status LowCardinality(String), title String',
    ('new', 'New'), ('paid', 'Paid'), ('shipped', 'Shipped'));

-- +modhouse down
DROP VIEW IF EXISTS v_order_statuses ON CLUSTER '{cluster}' SYNC;
