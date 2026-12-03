-- Deduplication of payments by a refreshable view. Kafka delivers at least once, so
-- raw_payment_v1_event holds duplicates; every 10 seconds this view appends to payments
-- the payments of the tail of raw_payment_v1_event that payments does not have yet.
--
--   1. The window of reading: from the newest clickhouse_created_date in payments (the
--      watermark) minus an overlap of 1 hour, so that rows that had not reached this
--      replica by replication at the last refresh are read now.
--   2. The anti-join: a payment_id already in payments within 1 day of the watermark
--      (the window of checking, wider than that of reading) is not appended again.
--   3. LIMIT 1 BY: the duplicates within one refresh collapse to one row.
--   4. is_deleted: a row marked by hand in raw_payment_v1_event is not moved.
--   5. The view parses the messages (JSONExtract into Nullable: a missing field or a
--      wrong type is NULL, never a silent 0) and moves those that parsed: the others
--      stay in raw_payment_v1_event only, never in payments with a default value.
--
-- payments is clean at once (a plain MergeTree, no FINAL for the readers) and its
-- ORDER BY serves the reports, not the deduplication.
--
-- Assumptions — where this breaks, silently:
--   a. A duplicate is the same payment_id with the same content (which copy LIMIT 1 BY
--      keeps does not matter); the producer gives each payment a unique payment_id. It
--      need not grow with time: the windows are by the time of insert.
--   b. clickhouse_created_date is set by the replica that inserted the row: the clocks of
--      the replicas agree (NTP) much better than the overlap of 1 hour.
--   c. The overlap of 1 hour: a row that reaches this replica (by replication, while
--      its own consumer moves the watermark on) more than 1 hour after the watermark is
--      never moved. A replica that was down does not lose rows: its view did not
--      refresh either, the watermark stayed. Check:
--        SELECT JSONExtract(json_message, 'payment_id', 'Nullable(UInt64)') AS payment_id
--        FROM raw_payment_v1_event
--        WHERE NOT is_deleted AND payment_id NOT IN (SELECT payment_id FROM payments)
--      lists them, with those that did not parse.
--   d. The window of checking of 1 day: a duplicate that comes later is appended. The
--      topic is not read again deeper than a day (a reset of the offsets of the
--      group): messages read again get a new clickhouse_created_date, older than the
--      window in payments; before such a reset, the payments of its period are
--      deleted from payments or excluded with is_deleted.
--   e. One shard: the view reads the raw_payment_v1_event of its own shard. On several
--      shards it needs replicas: one_per_shard (objects of module.yaml), and a duplicate
--      that reaches another shard is not caught.
--   f. One copy of the view: modhouse creates a refreshable view on one replica, verify
--      checks that there is one; two copies would append the same rows.
--   g. A refresh that fails is repeated safely: an INSERT … SELECT is not atomic, but
--      the next refresh starts from the same watermark and the anti-join drops what
--      the failed one appended.
--   h. if(mark != 0, …): on an empty payments max() is 1970-01-01, and subtracting a
--      day from it would overflow DateTime to 2106 and read nothing.
--   i. is_deleted excludes a row before it is moved; a moved one stays in payments.
--   j. Without DEFINER the view refreshes as the user that created it: in production
--      a technical user with the least rights is set (DEFINER = … SQL SECURITY
--      DEFINER), so that the view keeps working when the user of the deploy changes.
--      modhouse removes DEFINER from schema/ today, so this example has none.
--   k. The cost: every 10 seconds the tail of raw_payment_v1_event, the payment_id of
--      1 day of payments and the max() over payments are read; on a large stream the
--      period and the windows are tuned.
CREATE MATERIALIZED VIEW IF NOT EXISTS rmv_payments
REFRESH EVERY 10 SECOND APPEND TO payments
AS WITH (SELECT max(clickhouse_created_date) FROM payments) AS mark
SELECT
    assumeNotNull(payment_id) AS payment_id,
    assumeNotNull(order_id) AS order_id,
    assumeNotNull(method) AS method,
    assumeNotNull(amount) AS amount,
    assumeNotNull(paid_at) AS paid_at,
    clickhouse_created_date,
    now() AS clickhouse_moved_date
FROM
(
    SELECT
        JSONExtract(json_message, 'payment_id', 'Nullable(UInt64)') AS payment_id,
        JSONExtract(json_message, 'order_id', 'Nullable(UInt64)') AS order_id,
        JSONExtract(json_message, 'payload', 'method', 'Nullable(String)') AS method,
        JSONExtract(json_message, 'payload', 'amount', 'Nullable(Decimal(18, 2))') AS amount,
        JSONExtract(json_message, 'paid_at', 'Nullable(DateTime)') AS paid_at,
        clickhouse_created_date
    FROM raw_payment_v1_event
    WHERE kafka_error = '' AND NOT is_deleted AND payment_id IS NOT NULL AND order_id IS NOT NULL
        AND method IS NOT NULL AND amount IS NOT NULL AND paid_at IS NOT NULL
)
WHERE clickhouse_created_date >= if(mark != 0, mark - toIntervalHour(1), toDateTime(0))
    AND payment_id NOT IN (
        SELECT payment_id FROM payments
        WHERE clickhouse_created_date >= if(mark != 0, mark - toIntervalDay(1), toDateTime(0))
    )
LIMIT 1 BY payment_id;
