# Migration playbook

SQL templates for ClickHouse changes that need more than one statement. Every template
is written for a cluster (`ON CLUSTER '{cluster}'`, `Replicated*` engines without
arguments, [below](#replicated-tables)); on a single node drop the `ON CLUSTER` clauses
and use the engines without `Replicated`. Statements are idempotent, because a failed
migration is run again from its first statement
([POLICY.md](POLICY.md#versioned-migrations)).

The behaviour described here was checked on ClickHouse 25.3 and 26.10 with two
replicas. The names come from [`examples/shop`](../../examples/shop).

After a migration, run `modhouse schema refresh` so that `schema/` follows; `schema/` is
not edited by hand ([POLICY.md](POLICY.md#changing-an-installed-module)).

---

## Replicated tables

Write replicated engines without the Keeper path and replica name:

```sql
CREATE TABLE IF NOT EXISTS orders ON CLUSTER '{cluster}' ( … )
ENGINE = ReplicatedMergeTree
ORDER BY (created_at, id);

CREATE TABLE IF NOT EXISTS customers ON CLUSTER '{cluster}' ( … )
ENGINE = ReplicatedReplacingMergeTree(updated_at)
ORDER BY id;
```

- **The server fills them in** from its settings `default_replica_path` (default
  `/clickhouse/tables/{uuid}/{shard}`) and `default_replica_name` (default `{replica}`),
  and `SHOW CREATE` prints them. The path is the administrators' choice, in one place,
  and every table gets its own.
- **Only with `ON CLUSTER`.** In an `Atomic` database, a `CREATE` without it is refused
  (code 36): `{uuid}` must be the same on every replica, and only `ON CLUSTER` gives
  one UUID to all of them.
- **The settings must be equal on every replica.** With `ON CLUSTER`, each replica
  fills in its own; with different values, the replicas of one table get different
  paths and do not replicate, with no error. The preflight of `install` checks it, and
  that the macros of the defaults (`{shard}`, `{replica}`) exist on every replica.
- **`schema refresh` keeps the form you wrote**, also when it writes a file from the
  server after an `ALTER`. `dump.replicated_args: omit` does the same for `schema dump` of a
  live database ([CONFIGURATION.md](CONFIGURATION.md#dump)).
- **An explicit path needs `{uuid}` and `{shard}`:**
  `ReplicatedMergeTree('/clickhouse/tables/{uuid}/{shard}', '{replica}')`. With
  `ON CLUSTER`, `{uuid}` is the same on every host, also on the hosts of other shards;
  without `{shard}` all the shards share one path and become replicas of each other.
  For `{uuid}` against `{table}`, see [Recreate a table](#recreate-a-table).

## Distributed tables

A `Distributed` table and its local tables are your design: modhouse adds no rule about
them, and its probes never write through a `Distributed` table into another database
(such a table is not probed). Look after by hand:

- **The columns of the two tables.** A column added to the local tables is added to the
  `Distributed` table too, in the same migration. modhouse does not compare them: an
  `ALIAS` only on the `Distributed` table, a subset of columns or a wider type are valid.
- **Pending inserts before a column is dropped or changed.** Inserts waiting in the queue
  of the `Distributed` table fail with `No such column` after the change (they stay in
  the queue, they are not lost). Flush them first:

  ```sql
  SYSTEM FLUSH DISTRIBUTED orders ON CLUSTER '{cluster}';
  ALTER TABLE orders_local ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS legacy;
  ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS legacy;
  ```

## Add a column

```sql
-- +modhouse up
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new' AFTER amount;

-- +modhouse down
ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS status;
```

Views that select `*` do not pick up the column until they are recreated. Recreate
them in the same migration (`CREATE OR REPLACE VIEW … ON CLUSTER`).

## Rename a column

```sql
ALTER TABLE orders ON CLUSTER '{cluster}' RENAME COLUMN IF EXISTS status TO state;
CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS SELECT …, state FROM orders …;
```

`RENAME COLUMN IF EXISTS` is a no-op the second time. ClickHouse does not update views,
MVs or dictionaries that use the old name, so change them in the same migration.

## Fill a new column (backfills)

A column added with a `DEFAULT` expression returns computed values for old rows, but
they are not stored. To store them:

```sql
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS amount_cents UInt64 DEFAULT toUInt64(amount * 100);
ALTER TABLE orders ON CLUSTER '{cluster}'
    MATERIALIZE COLUMN amount_cents SETTINGS mutations_sync = 2;
```

To change stored values, write a condition that becomes false once a row is
fixed. The mutation then converges, and a re-run does nothing:

```sql
ALTER TABLE orders ON CLUSTER '{cluster}'
    UPDATE status = 'paid' WHERE status = 'new' AND paid_at IS NOT NULL
    SETTINGS mutations_sync = 2;
```

`mutations_sync = 2` waits until every replica has finished, so the next statement sees
the result. Mutations rewrite whole parts. On large tables, plan for the time and the
disk space.

### Backfills

`INSERT … SELECT` is not idempotent by itself. Make it so in one of these ways:

- The target is filled only by this backfill: truncate it first.

  ```sql
  TRUNCATE TABLE IF EXISTS reports__daily_revenue_backfill ON CLUSTER '{cluster}';
  INSERT INTO reports__daily_revenue_backfill SELECT … FROM orders;
  ```

- The target collapses duplicates (`ReplacingMergeTree` with the same key): a repeated
  insert produces rows that merges remove. Readers must use `FINAL` or aggregate until
  the merges happen.
- The target is also written by a stream: [pause the stream](#pause-a-stream), then
  insert only what is missing (`WHERE (key) NOT IN (SELECT key FROM target)`), then
  resume the stream.

## Add an index or a projection

`ADD INDEX` and `ADD PROJECTION` change only the metadata: the new index or projection
covers the parts written after it, and queries over the existing data do not use it
until those parts merge. Materialize it in the same migration (or a later one):

```sql
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD INDEX IF NOT EXISTS idx_customer customer_id TYPE bloom_filter GRANULARITY 4;
ALTER TABLE orders ON CLUSTER '{cluster}'
    MATERIALIZE INDEX idx_customer SETTINGS mutations_sync = 2;
```

`MATERIALIZE PROJECTION` works the same way. Both are mutations: they rewrite the parts,
so plan for the time on a large table, and a re-run materializes again. Rule
`materialize_after_add` (`lint --base-ref`, `modhouse check`; a warning by default)
names an `ADD` without its `MATERIALIZE` in the new migrations, unless they create the
table too. Allow the rule for the table by a policy, or for the statement with
`-- +modhouse allow materialize_after_add: <reason>`, when leaving the old data unindexed is
deliberate.

## Change the query of a materialized view

```sql
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS orders UInt64 AFTER revenue;

ALTER TABLE reports__mv_daily_revenue ON CLUSTER '{cluster}' MODIFY QUERY
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue,
    count() AS orders
FROM orders
GROUP BY day, country;
```

- `MODIFY QUERY` changes the MV in place, so no inserts are missed. Unlike dropping
  and recreating the MV, there is no gap. Rows written earlier are not recomputed;
  backfill them if needed.
- **Qualify dictionary names inside `ON CLUSTER` DDL.** The distributed DDL worker
  runs the statement without a current database. In `ALTER TABLE … MODIFY QUERY`,
  `dictGet('dict_customers', …)` fails with "Dictionary not found", so write
  `'${CH_DB}.dict_customers'`. `CREATE VIEW … ON CLUSTER` resolved the unqualified name in
  our tests, but qualifying is safe everywhere and is what `schema refresh` writes.
- Repeating the statement is harmless: it sets the same query again.
- **If you must drop and re-create an MV, drop it with `SYNC`.** A `DROP` without `SYNC`
  followed by `CREATE` under the same name has left the new MV with no source edge on
  25.5 after a later `DROP … SYNC` in another migration: no table listed it in
  `dependencies_table`, and inserts no longer fired it (`MODIFY QUERY` did
  not restore the edge, a re-create after `DROP … SYNC` did). `schema refresh` fails on such an MV ("fires on no
  table"). A re-create misses the inserts between the two statements: pause the stream
  first ([below](#pause-a-stream)) or backfill.

## Recreate a table

Changing `ORDER BY`, `PARTITION BY`, the primary key or the engine needs a new table:
create it, copy the data, swap the names, drop the old one. Split it into migrations so
that the one statement that cannot be repeated, `EXCHANGE TABLES`, is alone:

```sql
-- 20260201100000_orders_pause.sql: stop the writers (see "Pause a stream")
DETACH TABLE IF EXISTS mv_kafka_orders ON CLUSTER '{cluster}';

-- 20260201100100_orders_new.sql: the new table, filled from the old one
CREATE TABLE IF NOT EXISTS orders_new ON CLUSTER '{cluster}' ( … )
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(created_at)
ORDER BY (customer_id, created_at, id);
TRUNCATE TABLE IF EXISTS orders_new ON CLUSTER '{cluster}';
INSERT INTO orders_new SELECT * FROM orders;

-- 20260201100200_orders_exchange.sql
EXCHANGE TABLES orders_new AND orders ON CLUSTER '{cluster}';

-- 20260201100300_orders_cleanup.sql
DROP TABLE IF EXISTS orders_new ON CLUSTER '{cluster}' SYNC;
ATTACH TABLE IF NOT EXISTS mv_kafka_orders ON CLUSTER '{cluster}';
```

- `EXCHANGE TABLES` swaps the names atomically. It needs the `Atomic` database engine,
  the default.
- Materialized views, views and dictionaries find their tables by name. After the
  exchange they read from and write to the new table. `CREATE OR REPLACE TABLE` keeps
  them too.
- **Never `RENAME` a table a materialized view reads.** Up to 26.3 the view stays with
  the old name and fires on whatever table takes it next. On 26.10 its edge moves to the
  renamed table while its query still names the old one, and inserts into either table
  never reach the view, with no error. Swap with `EXCHANGE TABLES` instead. Rule
  `rename_of_view_source` (`lint --base-ref`, `modhouse check`) refuses such a
  `RENAME` in a new migration.
- **The Keeper path must have `{uuid}`, not `{table}`.** The default path has it
  ([Replicated tables](#replicated-tables)); check an explicit one. The path is fixed
  when a table is created and travels with it through `EXCHANGE`. With `{table}`, the
  new `orders` keeps the path `…/orders_new`. The next table created as `orders_new`
  then lands on the path of the live table, and ClickHouse refuses it with
  `METADATA_MISMATCH` (or, if the columns match, makes it a replica of the live table).
  `{uuid}` gives every table its own path.
- If the connection dropped during the exchange migration, its outcome is unknown. Check
  `SHOW CREATE TABLE orders` before running `install` again.
- The copy needs disk space for a second table. Inserts into `orders` after the copy
  started are lost unless the writers are paused.

## Pause a stream

A Kafka (or RabbitMQ, NATS, …) table is consumed only while a materialized view is
attached to it. Detach the MV, and messages wait in the broker, with offsets kept, until
the MV is attached again:

```sql
DETACH TABLE IF EXISTS mv_kafka_orders ON CLUSTER '{cluster}';
-- … the change …
ATTACH TABLE IF NOT EXISTS mv_kafka_orders ON CLUSTER '{cluster}';
```

Both statements are no-ops when repeated. `DETACH` without `PERMANENTLY` lasts until
the server restarts, so keep the pause short: within one migration, or in consecutive
migrations of one `install`. While the MV is detached, `verify` reports it as missing.

This pauses the stream only when the MV is its only view: with several, the others keep
consuming and committing offsets, and the detached one misses what they read.

## One view per stream

A Kafka, FileLog, S3Queue (…) table starts reading as soon as one of its views is
ready. A second view created later, by a fresh install or by a migration that drops and
re-creates it, misses what the first one has read. Rule `one_view_per_stream` refuses
a stream with several views. Give the stream one view into a table and attach the
other views to that table:

```sql
-- the only view of the stream
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_kafka_orders ON CLUSTER '{cluster}' TO orders AS
SELECT … FROM kafka_orders;

-- the others read the table
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders_audit ON CLUSTER '{cluster}' TO orders_audit AS
SELECT … FROM orders;
```

If the rows only pass through, the table can have the `Null` engine: it keeps nothing,
and the views attached to it still fire. Order C creates `mv_kafka_orders` last, after
every view of `orders`, so a backlog reaches all of them.

## Change a Kafka table

External-engine tables cannot be altered (`MODIFY SETTING` is not supported by the Kafka
engine). Recreate the table and its MV:

```sql
DROP TABLE IF EXISTS mv_kafka_orders ON CLUSTER '{cluster}' SYNC;
DROP TABLE IF EXISTS kafka_orders ON CLUSTER '{cluster}' SYNC;
CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}' ( … )
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}',
         kafka_topic_list = '${TOPIC_PREFIX}orders',
         kafka_group_name = 'shop_orders',
         kafka_format = 'JSONEachRow';
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_kafka_orders ON CLUSTER '{cluster}' TO orders AS
SELECT … FROM kafka_orders;
```

Keep `kafka_group_name`, and consumption continues from the committed offsets. A new
group name starts at the group's initial offset.

## Views and dictionaries

Recreate them with `CREATE OR REPLACE` in a migration; `schema refresh` then rewrites
the file of the object in `schema/`:

```sql
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}' ( … )
PRIMARY KEY id
SOURCE(CLICKHOUSE(QUERY 'SELECT id, name, country FROM ${CH_DB}.customers FINAL'
                  USER 'default' PASSWORD '${CH_PASSWORD}'))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());
```

A dictionary `QUERY` does not resolve unqualified table names in its database, so
qualify them (`${CH_DB}.customers`).

## Keep secrets out of SQL

A password substituted from `${CH_PASSWORD}` ends up in the text of the statement. modhouse
hides the values of variables in what it writes itself (MODULE_FORMAT.md, "SQL file
processing"), but the statement also reaches the server, and an error can repeat a cut
fragment of it. Keep credentials in a **named collection** of the server configuration
instead, and name the collection in the SQL:

```xml
<!-- config.d/named_collections.xml, deployed with the server -->
<clickhouse>
    <named_collections>
        <shop_clickhouse>
            <host>localhost</host>
            <port>9000</port>
            <user>default</user>
            <password from_env="CH_PASSWORD"/>
        </shop_clickhouse>
        <shop_kafka>
            <kafka_broker_list>kafka:9092</kafka_broker_list>
            <kafka_sasl_password from_env="KAFKA_PASSWORD"/>
        </shop_kafka>
    </named_collections>
</clickhouse>
```

```sql
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}' ( … )
PRIMARY KEY id
SOURCE(CLICKHOUSE(NAME shop_clickhouse DB '${CH_DB}' TABLE 'customers'))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());

CREATE TABLE IF NOT EXISTS kafka_orders ON CLUSTER '{cluster}' ( … )
ENGINE = Kafka(shop_kafka, kafka_topic_list = 'orders', kafka_group_name = 'shop',
               kafka_format = 'JSONEachRow');
```

The DDL, `schema.lock` and `system.query_log` then hold the name of the collection,
not the secret. The user that runs the migrations needs access to the collection: on
26.8 the Kafka table was refused without `GRANT NAMED COLLECTION ON shop_kafka` (or
`named_collection_control` in the user's settings), the dictionary was not.

## Refreshable materialized views

Refreshable MVs live on one replica (the default policy for kind `rmv`, `replicas: one`): they are created
without `ON CLUSTER`, on the server modhouse is connected to, one copy in the cluster. An
RMV that reads local tables of a sharded cluster needs one copy per shard: a policy with
`replicas: one_per_shard` and a DDL that places it so.

- **Into a replicated table, use `APPEND`.** In a non-replicated database, ClickHouse
  refuses a refreshable MV that replaces the contents of a replicated table. Write
  snapshots with `APPEND` into a `ReplacingMergeTree` (as `reports__customer_snapshots`
  in the example), or a table the readers aggregate.
- **Change the query:** `ALTER TABLE reports__rmv_customer_snapshots MODIFY QUERY …`.
  **Change the schedule:** repeat the mode, e.g.
  `MODIFY REFRESH EVERY 1 HOUR APPEND`. ClickHouse refuses to add or remove `APPEND`.
- These statements, and `SYSTEM REFRESH VIEW`, only work on the server that has the
  RMV. `SYSTEM REFRESH VIEW` has no `ON CLUSTER`. A migration reaches that server only
  if modhouse connects to it, e.g. as the first host of `connection.hosts`. Otherwise
  recreate the RMV: `DROP TABLE IF EXISTS … ON CLUSTER '{cluster}'` removes it wherever
  it is, and `CREATE MATERIALIZED VIEW IF NOT EXISTS …` without `ON CLUSTER` creates it
  on the connected server. An `APPEND` RMV loses no data that way.
- **After a backfill of its sources**, the RMV catches up at its next scheduled refresh.
  To refresh now, run `SYSTEM REFRESH VIEW <rmv>` and `SYSTEM WAIT VIEW <rmv>` on its
  server. In a scenario, put both in a `.sql` file of `given/` after the data
  ([TESTING.md](TESTING.md)).
- **Restoring a cluster bypasses this placement.** A schema dump of one replica misses
  an RMV that lives on another; a dump applied to every replica creates the RMV on each,
  and each refreshes. After a restore, `modhouse verify` checks the placement (exactly one
  replica per shard). An RMV in a `Replicated` database of its own avoids the placement
  altogether (probed in [SERVER_FACTS](../research/SERVER_FACTS.md), "RMVs in a separate
  `Replicated` database"), but modhouse does not support it yet.

## Drop an object

```sql
-- +modhouse up
DROP VIEW IF EXISTS v_orders_enriched_old ON CLUSTER '{cluster}';
-- +modhouse allow destructive_change: the archive is exported, nobody reads it
DROP TABLE IF EXISTS orders_archive ON CLUSTER '{cluster}' SYNC;
```

Remove the readers first. Drop a materialized view before its target: while a view has
no target, every insert into its source fails ("Table … doesn't exist"), and a stream
it reads stops consuming. `schema refresh` removes the file from `schema/`; a renamed
object (`RENAME TABLE a TO b`) moves to `b.sql` in the folder of `a.sql`. A Down
section that recreates a dropped table cannot bring its data back. Leave Down out
rather than promise a rollback that loses data.

## Before merging

- The migration ran locally twice: `modhouse rollback` (or a failure halfway) and
  `modhouse install` again.
- `modhouse check --base-ref <target>` passes (lint, consistency, install, test).
- Long mutations, copies and stream pauses are announced to the people who run the
  environments.
