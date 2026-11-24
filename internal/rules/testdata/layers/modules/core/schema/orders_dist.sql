CREATE TABLE IF NOT EXISTS orders_dist ON CLUSTER '{cluster}' (id UInt64) ENGINE = Distributed('{cluster}', currentDatabase(), orders_local, id)
