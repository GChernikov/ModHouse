CREATE TABLE IF NOT EXISTS orders_all ON CLUSTER c (id UInt64) ENGINE = Distributed(c, currentDatabase(), orders)
