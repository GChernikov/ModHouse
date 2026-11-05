SET allow_suspicious_low_cardinality_types = 1;
CREATE TABLE IF NOT EXISTS shop_t ON CLUSTER '{cluster}' (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY tuple()
