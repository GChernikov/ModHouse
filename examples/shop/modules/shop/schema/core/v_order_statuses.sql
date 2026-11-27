CREATE OR REPLACE VIEW v_order_statuses ON CLUSTER '{cluster}' AS
SELECT * FROM VALUES('status LowCardinality(String), title String',
    ('new', 'New'), ('paid', 'Paid'), ('shipped', 'Shipped'));
