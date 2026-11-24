-- The refreshable view runs on its schedule: a test triggers it and waits.
SYSTEM REFRESH VIEW reports__rmv_customer_snapshots;
SYSTEM WAIT VIEW reports__rmv_customer_snapshots;
