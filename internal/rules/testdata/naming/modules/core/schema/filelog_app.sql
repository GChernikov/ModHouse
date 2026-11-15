CREATE TABLE IF NOT EXISTS filelog_app ON CLUSTER c (line String) ENGINE = FileLog('/var/log/app', 'LineAsString')
