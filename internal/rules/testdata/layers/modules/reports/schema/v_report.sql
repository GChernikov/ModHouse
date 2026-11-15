CREATE VIEW IF NOT EXISTS v_report ON CLUSTER c (`id` UInt64, `c` String) AS SELECT id, dictGet('dict_currency', 'id', id) AS c FROM payments
