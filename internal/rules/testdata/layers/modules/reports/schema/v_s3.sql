CREATE VIEW IF NOT EXISTS v_s3 ON CLUSTER c (`x` String) AS SELECT x FROM s3('http://bucket/x.csv') COMMENT 'From the bucket'
