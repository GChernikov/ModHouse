# Migration playbook

SQL templates for ClickHouse changes that need more than one statement. Every template
is written for a cluster (`ON CLUSTER '{cluster}'`, `Replicated*` engines without
arguments, [below](#replicated-tables)); on a single node drop the `ON CLUSTER` clauses
and use the engines without `Replicated`. Statements are idempotent, because a failed
migration is run again from its first statement
([POLICY.md](POLICY.md#versioned-migrations)).

The names come from [`examples/shop`](https://github.com/gchernikov/modhouse/tree/main/examples/shop), and a template with a path
above it is a migration of its history, as it is: the CI of ModHouse runs every one of
them down and up again on each change and compares the result with a fresh install
(`go test .` checks that the text here is the file). The other blocks illustrate.

After a migration, run `modhouse schema refresh` so that `schema/` follows; `schema/` is
not edited by hand ([POLICY.md](POLICY.md#changing-an-installed-module)).

---

## Replicated tables

Write replicated engines without the Keeper path and replica name:

```sql
CREATE TABLE IF NOT EXISTS orders ON CLUSTER '{cluster}' ( … )
ENGINE = ReplicatedMergeTree
ORDER BY (customer_id, created_at, id);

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

A `Distributed` table and its local tables are your design: ModHouse adds no rule about
them, and its probes never write through a `Distributed` table into another database
(such a table is not probed). Look after by hand:

- **The columns of the two tables.** A column added to the local tables is added to the
  `Distributed` table too, in the same migration. ModHouse does not compare them: an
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

<!-- examples/shop/modules/shop/migrations/20260115100000_orders_status.sql -->
```sql
-- +modhouse up
-- Orders get a status; the enriched view exposes it.
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new' AFTER amount;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('dict_customers', 'country', o.customer_id) AS country
FROM orders AS o;

-- +modhouse down
CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.customer_id AS customer_id,
    dictGet('dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('dict_customers', 'country', o.customer_id) AS country
FROM orders AS o;

ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS status;
```

Views that select `*` do not pick up the column until they are recreated. Recreate
them in the same migration (`CREATE OR REPLACE VIEW … ON CLUSTER`).

## Rename a column

<!-- examples/shop/modules/shop/migrations/20260215100000_orders_status_to_state.sql -->
```sql
-- +modhouse up
-- status becomes state. ClickHouse does not change the views that read the old name:
-- the enriched view is recreated in the same migration.
ALTER TABLE orders ON CLUSTER '{cluster}' RENAME COLUMN IF EXISTS status TO state;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.state AS state,
    o.customer_id AS customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('${CH_DB}.dict_customers', 'country', o.customer_id) AS country
FROM orders AS o;

-- +modhouse down
ALTER TABLE orders ON CLUSTER '{cluster}' RENAME COLUMN IF EXISTS state TO status;

CREATE OR REPLACE VIEW v_orders_enriched ON CLUSTER '{cluster}' AS
SELECT
    o.id AS id,
    o.created_at AS created_at,
    o.amount AS amount,
    o.status AS status,
    o.customer_id AS customer_id,
    dictGet('${CH_DB}.dict_customers', 'name', o.customer_id) AS customer_name,
    dictGet('${CH_DB}.dict_customers', 'country', o.customer_id) AS country
FROM orders AS o;
```

`RENAME COLUMN IF EXISTS` is a no-op the second time. ClickHouse does not update views,
MVs or dictionaries that use the old name, so change them in the same migration.

## Fill a new column (backfills)

A column added with a `DEFAULT` expression returns computed values for old rows, but
they are not stored. To store them:

<!-- examples/shop/modules/shop/migrations/20260201100000_orders_amount_cents.sql -->
```sql
-- +modhouse up
-- Orders get the amount in cents. A DEFAULT expression computes it for old rows on
-- read; MATERIALIZE COLUMN stores it, mutations_sync = 2 waits for every replica.
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS amount_cents UInt64 DEFAULT toUInt64(amount * 100) AFTER amount;

ALTER TABLE orders ON CLUSTER '{cluster}'
    MATERIALIZE COLUMN amount_cents SETTINGS mutations_sync = 2;

-- +modhouse down
ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS amount_cents;
```

To change stored values, write a condition that becomes false once a row is
fixed. The mutation then converges, and a re-run does nothing:

```sql
ALTER TABLE orders ON CLUSTER '{cluster}'
    UPDATE state = 'paid' WHERE state = 'new' AND paid_at IS NOT NULL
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

<!-- examples/shop/modules/shop/migrations/20260205100000_orders_customer_index.sql -->
```sql
-- +modhouse up
-- Orders are looked up by customer: a skip index, materialized for the parts that exist.
ALTER TABLE orders ON CLUSTER '{cluster}'
    ADD INDEX IF NOT EXISTS idx_customer customer_id TYPE bloom_filter GRANULARITY 4;

ALTER TABLE orders ON CLUSTER '{cluster}'
    MATERIALIZE INDEX idx_customer SETTINGS mutations_sync = 2;

-- +modhouse down
ALTER TABLE orders ON CLUSTER '{cluster}' DROP INDEX IF EXISTS idx_customer;
```

`MATERIALIZE PROJECTION` works the same way. Both are mutations: they rewrite the parts,
so plan for the time on a large table, and a re-run materializes again.

Rule `materialize_after_add` (`lint --base-ref`, `modhouse check`; a warning by default)
names an `ADD` without its `MATERIALIZE` in the new migrations, unless they create the
table too. Allow the rule for the table in `objects` of its module.yaml, or for the
statement with `-- +modhouse allow materialize_after_add: <reason>`, when leaving the old
data unindexed is deliberate.

## Change the query of a materialized view

Re-create the view while the stream that fills its source is paused: an insert between
the `DROP` and the `CREATE` would pass the view by, and a paused stream sends none, its
messages wait in the broker:

<!-- examples/shop/modules/reports/migrations/20260120100000_daily_revenue_orders.sql -->
```sql
-- +modhouse up
-- The daily revenue counts orders too: a new column, then the view again with the new
-- query. Rows written before the change have orders = 0.
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS orders UInt64 AFTER revenue;

-- While the view is re-created, inserts into orders would pass it by. The stream that
-- fills orders pauses (a view of module shop: detached and attached back here, it is a
-- pause, not a change of it): its messages wait in the broker.
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- SYNC: a view dropped without it and created again under its name can be left firing
-- on nothing.
DROP VIEW IF EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}' SYNC;

-- Inside ON CLUSTER DDL the dictionary name is qualified: the DDL worker has no current
-- database.
CREATE MATERIALIZED VIEW IF NOT EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}'
TO reports__daily_revenue AS
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue,
    count() AS orders
FROM orders
GROUP BY day, country;

ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- +modhouse down
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

DROP VIEW IF EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}' SYNC;

CREATE MATERIALIZED VIEW IF NOT EXISTS reports__mv_daily_revenue ON CLUSTER '{cluster}'
TO reports__daily_revenue AS
SELECT
    toDate(created_at) AS day,
    dictGet('${CH_DB}.dict_customers', 'country', customer_id) AS country,
    sum(amount) AS revenue
FROM orders
GROUP BY day, country;

ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- The old view writes no orders any more: the column goes last.
ALTER TABLE reports__daily_revenue ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS orders;
```

- **Pause what writes into the source.** Here `orders` is filled by the stream of module
  shop, through `raw_order_v1_event` and `mv_orders`; the pause detaches the view of the
  Kafka table, the first link ([Pause a stream](#pause-a-stream)). Pausing a link
  further down loses data: a row written into `raw_order_v1_event` while `mv_orders` is
  detached never reaches `orders`.
- **The stream of another module.** A module re-creates its own view and pauses the
  stream it reads, even of another module: a `DETACH` of a view over a stream and its
  `ATTACH` later in the same section are a pause, not a change, for rule
  `no_foreign_writes`. Its own migration is the only place for the pause: `install`
  applies the migrations module by module, so a pause in a migration of shop would end
  before the migration of reports starts. Where the stream was left out, the pause
  fails ([Pause a stream](#pause-a-stream)): an environment without the stream of shop
  cannot run this migration of reports either.
- **Keep the pause short.** The column is added before it and dropped after it; the
  pause holds only the `DROP` and the `CREATE`. A long statement under a pause (a
  backfill) is a lag of the stream for as long as it runs.
- **Writers modhouse does not see are not paused**: an application or an ETL that
  inserts into the source directly. Stop them for the change, or accept the gap.
- **Drop with `SYNC`.** A `DROP` without `SYNC` followed by `CREATE` under the same name
  has left the new MV with no source edge on 25.5 after a later `DROP … SYNC` in another
  migration: no table listed it in `dependencies_table`, and inserts no longer fired it
  (`MODIFY QUERY` did not restore the edge, a re-create after `DROP … SYNC` did).
  `schema refresh` fails on such an MV ("fires on no table").
- **Qualify dictionary names inside `ON CLUSTER` DDL.** The distributed DDL worker runs
  the statement without a current database: `dictGet('dict_customers', …)` in `ALTER
  TABLE … ON CLUSTER … MODIFY QUERY` fails with "Dictionary not found". Write
  `'${CH_DB}.dict_customers'`; `CREATE VIEW … ON CLUSTER` resolved the unqualified name in
  our tests, but qualifying is safe everywhere and is what `schema refresh` writes.
- Rows written before the change are not recomputed; backfill them if needed.
- Every statement can be repeated: a failed run is run again, and while it has not
  finished, the stream stays paused and its messages wait.
- **`ALTER TABLE … MODIFY QUERY`** changes the query in place, without a pause, and
  ClickHouse documents it as a change without interrupting ingestion. Both ways work
  with modhouse; the example shows the re-creation.

## Recreate a table

Changing `ORDER BY`, `PARTITION BY`, the primary key or the engine needs a new table:
create it, copy the data, swap the names, drop the old one. Split it into migrations so
that the one statement that cannot be repeated, `EXCHANGE TABLES`, is alone:

<!-- examples/shop/modules/shop/migrations/20260301100000_orders_pause.sql -->
```sql
-- +modhouse up
-- orders gets a new ORDER BY, which needs a new table (20260301100000-100300).
-- First the stream pauses: messages wait in the broker until its MV is attached again.
-- The view of the Kafka table pauses, not mv_orders: a message written into
-- raw_order_v1_event while mv_orders is detached would never reach orders.
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- +modhouse down
ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';
```

<!-- examples/shop/modules/shop/migrations/20260301100100_orders_new.sql -->
```sql
-- +modhouse up
-- The new table, filled from the old one; truncated first, so that a re-run copies once.
CREATE TABLE IF NOT EXISTS orders_new ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `amount_cents` UInt64 DEFAULT toUInt64(amount * 100),
    `state` LowCardinality(String) DEFAULT 'new',
    `created_at` DateTime,
    INDEX idx_customer customer_id TYPE bloom_filter GRANULARITY 4
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(created_at)
ORDER BY (customer_id, created_at, id);

-- +modhouse allow destructive_change: the new table holds only what this file copies
TRUNCATE TABLE IF EXISTS orders_new ON CLUSTER '{cluster}';

-- +modhouse allow non_idempotent_statement: the table is truncated above
INSERT INTO orders_new SELECT * FROM orders;

-- +modhouse down
DROP TABLE IF EXISTS orders_new ON CLUSTER '{cluster}' SYNC;
```

<!-- examples/shop/modules/shop/migrations/20260301100200_orders_exchange.sql -->
```sql
-- +modhouse up
-- The one statement that cannot be repeated, alone: the views find the new table by name.
-- +modhouse allow non_idempotent_statement: alone in its file, checked before a re-run
EXCHANGE TABLES orders_new AND orders ON CLUSTER '{cluster}';

-- +modhouse down
-- +modhouse allow non_idempotent_statement: alone in its file, checked before a re-run
EXCHANGE TABLES orders_new AND orders ON CLUSTER '{cluster}';
```

<!-- examples/shop/modules/shop/migrations/20260301100300_orders_cleanup.sql -->
```sql
-- +modhouse up
-- The old table goes, the stream resumes.
-- +modhouse allow destructive_change: the old table holds a copy of orders
DROP TABLE IF EXISTS orders_new ON CLUSTER '{cluster}' SYNC;

ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

-- +modhouse down
-- The old table again, as a copy of the current one: the exchange of its Down swaps
-- them back with every row.
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';

CREATE TABLE IF NOT EXISTS orders_new ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `customer_id` UInt64,
    `amount` Decimal(18, 2),
    `amount_cents` UInt64 DEFAULT toUInt64(amount * 100),
    `state` LowCardinality(String) DEFAULT 'new',
    `created_at` DateTime,
    INDEX idx_customer customer_id TYPE bloom_filter GRANULARITY 4
)
ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(created_at)
ORDER BY (created_at, id);

TRUNCATE TABLE IF EXISTS orders_new ON CLUSTER '{cluster}';

-- +modhouse allow non_idempotent_statement: the table is truncated above
INSERT INTO orders_new SELECT * FROM orders;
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
DETACH TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';
-- … the change …
ATTACH TABLE IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}';
```

Both statements are no-ops when repeated. `DETACH` without `PERMANENTLY` lasts until
the server restarts, so keep the pause short: within one migration, or in consecutive
migrations of one `install`. While the MV is detached, `verify` reports it as missing.

This pauses the stream only when the MV is its only view: with several, the others keep
consuming and committing offsets, and the detached one misses what they read.

- **Where the stream was left out** (`--skip-tag external`, an environment without a
  broker), the MV was never created, and `ATTACH TABLE IF NOT EXISTS` of a table that never
  existed is refused (code 390, checked on 26.8): a migration that pauses a stream fails
  there. Migrations always run, the tag skips schema objects only; a fresh install
  records the migrations without running them, so only an upgrade of such an
  environment meets it.
- **A stream off for longer than an install:** drop its MV in a migration, with a Down
  that creates it again, and create it in a later migration to turn the stream back
  on. Not `DETACH … PERMANENTLY`: a detached object is in no system table, `schema/`
  cannot say that it exists but is off, and a fresh install creates it attached.

## One view per stream

A Kafka, FileLog, S3Queue (…) table starts reading as soon as one of its views is
ready. A second view created later, by a fresh install or by a migration that drops and
re-creates it, misses what the first one has read. Rule `one_view_per_stream` refuses
a stream with several views. Give the stream one view into a table and attach the
other views to that table:

```sql
-- the only view of the stream
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}' TO raw_order_v1_event AS
SELECT … FROM kafka_order_v1_event;

-- the others read the table
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders ON CLUSTER '{cluster}' TO orders AS
SELECT … FROM raw_order_v1_event;
```

If the rows only pass through, the table can have the `Null` engine: it keeps nothing,
and the views attached to it still fire. Order C creates `mv_raw_order_v1_event` last,
after every view of `raw_order_v1_event`, so a backlog reaches all of them.

## Change a Kafka table

External-engine tables cannot be altered (`MODIFY SETTING` is not supported by the Kafka
engine). Recreate the table and its MV. The example turns on error mode `stream`: a
message the format cannot read comes on with its text in `_raw_message` and the error in
`_error`, and the raw table keeps it. A number of broken messages to skip
(`kafka_skip_broken_messages`) would drop them, kept nowhere: rule `stream_errors`
refuses it.

<!-- examples/shop/modules/shop/migrations/20260315100000_kafka_order_v1_event_error_stream.sql -->
```sql
-- +modhouse up
-- A message that was no JSON stopped the stream: in the default error mode the Kafka
-- engine stops at a message its format cannot read, until someone moves the offset past
-- it, and the message is lost. In mode stream it comes on as a row with its text in
-- _raw_message and the error in _error: raw_order_v1_event keeps it, mv_orders skips it.
-- A number of broken messages to skip would drop them, kept nowhere (rule stream_errors).
-- The Kafka engine has no MODIFY SETTING: the table and its MV are recreated, the MV
-- first; kafka_group_name stays, so consumption continues from the committed offsets.
DROP TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}' SYNC;

-- +modhouse allow destructive_change: a Kafka table keeps no rows, the messages stay in the broker
DROP TABLE IF EXISTS kafka_order_v1_event ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_order_v1_event ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}order_v1_event',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString', kafka_handle_error_mode = 'stream';

-- _error is String of Kafka, empty for a good message.
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}' TO raw_order_v1_event AS
SELECT
    if(_error = '', json_message, _raw_message) AS json_message,
    _error AS kafka_error,
    _partition AS kafka_partition,
    _offset AS kafka_offset,
    _timestamp AS kafka_timestamp
FROM kafka_order_v1_event;

-- +modhouse down
DROP TABLE IF EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}' SYNC;

DROP TABLE IF EXISTS kafka_order_v1_event ON CLUSTER '{cluster}' SYNC;

CREATE TABLE IF NOT EXISTS kafka_order_v1_event ON CLUSTER '{cluster}'
(
    `json_message` String
)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}order_v1_event',
    kafka_group_name = 'shop', kafka_format = 'JSONAsString';

CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw_order_v1_event ON CLUSTER '{cluster}' TO raw_order_v1_event AS
SELECT
    json_message,
    _partition AS kafka_partition,
    _offset AS kafka_offset,
    _timestamp AS kafka_timestamp
FROM kafka_order_v1_event;
```

Keep `kafka_group_name`, and consumption continues from the committed offsets. A new
group name starts at the group's initial offset.

## Views and dictionaries

Recreate them with `CREATE OR REPLACE` in a migration; `schema refresh` then rewrites
the file of the object in `schema/`:

<!-- examples/shop/modules/shop/migrations/20260401100000_dict_customers_lifetime.sql -->
```sql
-- +modhouse up
-- Customers change rarely: the dictionary reloads less often. A dictionary is changed
-- with CREATE OR REPLACE; its QUERY names the table with its database.
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());

-- +modhouse down
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'))
LIFETIME(MIN 60 MAX 300)
LAYOUT(HASHED());
```

A dictionary `QUERY` does not resolve unqualified table names in its database, so
qualify them (`${CH_DB}.customers`).

## Values of the environment

A value that differs between environments (a broker, a topic prefix, a cluster, a
password, a retention) is a placeholder, and it stands where `schema refresh` writes it
back by its place: the value of a setting of a table, the TTL of a table, an argument of
an engine that names a resource of the environment, a key of the `SOURCE` of a
dictionary, or the database variable
([the full list](../spec/MODULE_FORMAT.md#where-a-placeholder-may-stand)):

```sql
CREATE TABLE IF NOT EXISTS events ON CLUSTER '{cluster}' (id UInt64, day Date)
ENGINE = ReplicatedMergeTree ORDER BY id
TTL day + INTERVAL ${RETENTION_DAYS} DAY
SETTINGS storage_policy = '${STORAGE_POLICY}';

-- later: any ALTER keeps the placeholders at their places
ALTER TABLE events ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS source LowCardinality(String);
ALTER TABLE events ON CLUSTER '{cluster}' MODIFY TTL day + INTERVAL ${RETENTION_DAYS} DAY DELETE;
```

A column renamed that the TTL names needs the TTL written again in the same migration:
the server rewrites the TTL with the new name, which refresh cannot follow.

A query, a column or a name holds no placeholder: refresh could not tell where it stood.
Move the value out of the query into something the query names:

- a remote address into a `Distributed` table or a named collection
  (`remote(my_collection, …)`, `s3(my_collection, …)`);
- reference data into a dictionary, whose `SOURCE` takes the placeholders;
- a per-environment literal of a filter into a table or a dictionary the query reads.

## If schema refresh refuses

`schema refresh` writes nothing when it refuses (exit 2, `refresh_refused`); the error
names the object, the file and the line. What to do:

| Refusal | Why | What to do |
|---|---|---|
| `${X} stands where schema refresh cannot write it back` (rule `placeholder_place` too) | a placeholder in a column, a query, a name or another place refresh cannot write it back to | move the value [out of the query](#values-of-the-environment); write the database as `dump.database_var`; write the value itself if it is the same everywhere |
| `schema/ holds ${X} at …, which the file refresh writes does not hold` | after a takeover, refresh replays the old migrations, which write a literal where `schema/` has your placeholder (or the object is a copy, `CREATE … AS`, which takes the value of its source) | refresh with the commit of `schema/` as the base (`--base-ref`), or write the object with a full `CREATE` with the placeholder in a migration; a migration you changed in your branch: remove the file of the object and refresh again |
| `an unresolved placeholder in the definition or its source`, `the object copies a parameterized definition outside the supported CREATE AS settings and TTL` | the history cannot reconstruct a binding from the definition or the copied source; inherited table settings and TTL are supported, but other inherited bindings may not be | write the object with a full `CREATE` in a migration (a new object; for one with data, `CREATE OR REPLACE` drops the data: weigh it first) |
| `schema file changed its placeholder bindings without a migration`, `schema file with values hidden by canonical DDL changed without a migration` | a BASE definition was edited in HEAD and equal expanded values or hidden values cannot prove equivalence | write the change in a migration or revert the file |
| `variable substitution changes …` | a variable changes the SQL statement boundaries, kind, tracked DDL targets, commands or parameter addresses instead of supplying a value | keep the SQL structure in the migration and use placeholders only for values |
| `RENAME COLUMN of a column the TTL with a placeholder names` | the server rewrites the TTL with the new name | add `ALTER TABLE … MODIFY TTL` with the new name and the placeholder after the rename, in the same migration |
| `the server shows no engine.<n> where the statement writes a placeholder` (or another place) | the server shows the object otherwise than the statement wrote it: another number of engine arguments, a setting it does not keep | write the arguments of the engine in full, by position, or move them into a named collection |
| `the server hides a value … the file would hold '[HIDDEN]'` | a password the server hides, written as a value, in an object a migration changed | write the password as a placeholder (`'${CH_PASSWORD}'`) with a full `CREATE` in a migration |
| `… changes other.t, of another database` | a migration alters, drops or creates an object of another database; refresh follows names and would take it for the project's object of that name | change that database outside the migrations of modhouse; for the project's own database write no qualifier, or the database variable |
| the written files do not give what the migrations give (`ProofError`) | a schema file edited by hand without a migration | write a migration for the change and run refresh again, or revert the edit |
| the same, without a hand edit | the server shows the object otherwise than its history predicts: a defect of ModHouse or a new behaviour of the server | report it with the output of `--format json`; meanwhile define the object with a full `CREATE` in a migration |
| `REF` is no base, or a change that refresh cannot write into `schema/` | see [`schema refresh`](../spec/CLI.md#schema-refresh) | as the message says: another base ref, a rebase, `--module` of the other module |

## Keep secrets out of SQL

A password substituted from `${CH_PASSWORD}` ends up in the text of the statement. ModHouse
hides the values of variables in what it writes itself ([MODULE_FORMAT.md](../spec/MODULE_FORMAT.md), "SQL file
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

Refreshable MVs live on one replica (built in for kind `rmv`): they are created
without `ON CLUSTER`, on the server ModHouse is connected to, one copy in the cluster. An
RMV that reads local tables of a sharded cluster needs one copy per shard:
`replicas: one_per_shard` for it in `objects` of its module.yaml, and a DDL that places it
so.

- **Into a replicated table, use `APPEND`.** In a non-replicated database, ClickHouse
  refuses a refreshable MV that replaces the contents of a replicated table. Write
  snapshots with `APPEND` into a `ReplacingMergeTree` (as `reports__customer_snapshots`
  in the example), or a table the readers aggregate.
- **Change the query:** `ALTER TABLE reports__rmv_customer_snapshots MODIFY QUERY …`.
  **Change the schedule:** repeat the mode; ClickHouse refuses to add or remove `APPEND`:

    <!-- examples/shop/modules/reports/migrations/20260320100000_customer_snapshots_hourly.sql -->
  ```sql
  -- +modhouse up
  -- Snapshots every hour. A refreshable view lives on one replica, the one modhouse
  -- connects to: no ON CLUSTER. The mode is repeated, APPEND cannot be added or removed.
  ALTER TABLE reports__rmv_customer_snapshots MODIFY REFRESH EVERY 1 HOUR APPEND;

  -- +modhouse down
  ALTER TABLE reports__rmv_customer_snapshots MODIFY REFRESH EVERY 1 DAY APPEND;
  ```
- These statements, and `SYSTEM REFRESH VIEW`, only work on the server that has the
  RMV. `SYSTEM REFRESH VIEW` has no `ON CLUSTER`. A migration reaches that server only
  if ModHouse connects to it, e.g. as the first host of `connection.dsn`. Otherwise
  recreate the RMV: `DROP TABLE IF EXISTS … ON CLUSTER '{cluster}'` removes it wherever
  it is, and `CREATE MATERIALIZED VIEW IF NOT EXISTS …` without `ON CLUSTER` creates it
  on the connected server. An `APPEND` RMV loses no data that way.
- **After a backfill of its sources**, the RMV catches up at its next scheduled refresh.
  To refresh now, run `SYSTEM REFRESH VIEW <rmv>` and `SYSTEM WAIT VIEW <rmv>` on its
  server. In a scenario, put both in a `.sql` file of `given/` after the data
  ([TESTING.md](TESTING.md)).
- **Restoring a cluster bypasses this placement.** A schema dump of one replica misses an
  RMV that lives on another; a dump applied to every replica creates the RMV on each, and
  each refreshes. After a restore, `modhouse verify` checks the placement (exactly one
  replica per shard).
- **In a project whose database has engine `Replicated`** (`topology.mode: replicated`)
  there is no placement: the RMV is on every replica, its refreshes are coordinated (once
  per shard), and a dump of any replica has it; there it needs `APPEND` on more than one
  shard.
- **An RMV in a `Replicated` database of its own** next to an `Atomic` one (probed in
  [SERVER_FACTS](https://github.com/gchernikov/modhouse/blob/main/docs/research/SERVER_FACTS.md),
  "RMVs in a separate `Replicated` database") needs two databases per project, which
  ModHouse does not support yet.

## Drop an object

<!-- examples/shop/modules/shop/migrations/20260415100000_drop_v_orders_daily.sql -->
```sql
-- +modhouse up
-- The dashboard reads reports now: the view goes. Its Down recreates it and loses
-- nothing, a view holds no data; a Down that recreates a dropped table could not bring
-- its rows back, and is better left out.
DROP VIEW IF EXISTS v_orders_daily ON CLUSTER '{cluster}' SYNC;

-- +modhouse down
CREATE OR REPLACE VIEW v_orders_daily ON CLUSTER '{cluster}' AS
SELECT toDate(created_at) AS day, count() AS orders
FROM orders
GROUP BY day;
```

Remove the readers first. Drop a materialized view before its target: while a view has
no target, every insert into its source fails ("Table … doesn't exist"), and a stream
it reads stops consuming. `schema refresh` removes the file from `schema/`; a renamed
object (`RENAME TABLE a TO b`) moves to `b.sql` in the folder of `a.sql`. A Down
section that recreates a dropped table cannot bring its data back. Leave Down out
rather than promise a rollback that loses data.

## Deploy in stages

A release that replaces a column needs the application in between: add and fill the new
column, deploy the application that reads it, then drop the old one. `install --to`
runs the migrations of one release in steps:

```sh
modhouse plan --to 20260310120000      # what the first step runs
modhouse install --to 20260310120000   # add and fill status_code
# deploy the application that reads status_code
modhouse install                       # the rest: drop status
```

The target is a version of a migration file.

- Every selected module goes as far as that version (the history of the project as of it);
  `--module` narrows the run.
- Each module must be installed: the error names the installed ones to select.
- The run only goes forward: a database past the target is refused.
- After a step with migrations left, the verification checks where the present objects
  are, not that every object exists, and says so.
- A mutation queued by a backfill runs after `install` returns: wait for it
  (`system.mutations`) before the step that drops what it reads.

The same command walks a staging database migration by migration to find the one that
breaks a test. A migration that refers to an object a later migration of a module it
depends on creates (the timestamps of two branches merged out of order) passes a full
install, where the dependency goes first and whole, but fails at a target between the two.

## If a deployment fails

A failed `install` leaves its migration pending with a `failed` event, or `unknown` when
the answer of the server was lost: a timeout, a dropped connection, a killed client.
ClickHouse DDL is not transactional. The statements before the failed one stay applied, on
a cluster perhaps on some hosts only, and after a timeout the server may still finish the
statement.

Do not roll the schema back: a Down was written for a whole migration, not half of one,
and the Down of an `ADD COLUMN` drops what the new release wrote. Go forward: read what
ran, fix the migration if needed, run `install` again, check the result. The application
can go back to its previous release while the schema stays: a column is dropped or renamed
only after its readers changed ([POLICY.md](POLICY.md#changes-by-risk)), so the previous
release still reads it.

Runs that waited for the lock of the failed one stop with `failed_meanwhile` and run
nothing: one failure, not one per waiting container. A run started later runs the
migration again, so containers that `install` on start retry with every restart: bound
the restarts (`backoffLimit` of a Kubernetes Job, the restart policy of the
orchestrator) and alert on a failed deploy rather than letting a migration that fails
the same way run again and again.

**1. Find the run.** The error prints `run: <run_id>`, and `modhouse status` names it
next to the failed event (`run_id` in `modhouse_versions`). Every statement ModHouse
sends carries it in its `log_comment`:
`{"tool":"modhouse","database":"…","run":"…","file":"…","section":"up","statement":3}`.
A run killed before it recorded anything has no event: on a cluster the next `install`
logs the owner of the stale lock it takes over (`host:pid:run_id`); on a single server
search the logs below by `file` instead of `run`.

**2. Read what ran.** The queries take parameters: `clickhouse-client
--param_run=<run_id> --param_database=<database> --param_cluster=<cluster>` (`default`
on a single server). The logs are flushed every 7.5 seconds: wait, or run
`SYSTEM FLUSH LOGS ON CLUSTER '<cluster>'`.

```sql
-- journal: the events of the run
SELECT module, version, action, file, error, event_at
FROM modhouse_versions
WHERE run_id = {run:String}
ORDER BY event_at
```

```sql
-- queue: a statement ON CLUSTER, per host
SELECT JSONExtractString(settings['log_comment'], 'file') AS file,
       JSONExtractUInt(settings['log_comment'], 'statement') AS statement,
       host, status, exception_code, exception_text
FROM system.distributed_ddl_queue
WHERE JSONExtractString(settings['log_comment'], 'database') = {database:String}
  AND JSONExtractString(settings['log_comment'], 'run') = {run:String}
ORDER BY file, statement, host
```

- `Finished` with `exception_code` 0 is applied on that host, another code failed there.
- `Active` still runs.
- `Inactive` was not taken: the host is down or busy.

This is the most exact source of a statement `ON CLUSTER`; a single server has no queue
(the table answers "There is no Zookeeper configuration"). Its entries expire
(`distributed_ddl.task_max_lifetime`, a week by default). Up to 25.x the table can fail
with `No node` on a busy cluster while the server removes old tasks: run it again; on a
queue past `distributed_ddl.max_tasks_in_queue` that can last minutes, then read the hosts
from `query_log` below.

```sql
-- logs: every statement, on every host that ran it
SELECT JSONExtractString(log_comment, 'file') AS file,
       JSONExtractString(log_comment, 'section') AS section,
       JSONExtractUInt(log_comment, 'statement') AS statement,
       hostName() AS host, is_initial_query, query_kind, type, exception_code
FROM clusterAllReplicas({cluster:String}, system.query_log)
WHERE event_date >= yesterday()
  AND JSONExtractString(log_comment, 'database') = {database:String}
  AND JSONExtractString(log_comment, 'run') = {run:String}
ORDER BY file, section, statement, event_time_microseconds
```

- `QueryFinish` ran on that host, `ExceptionWhileProcessing` or `ExceptionBeforeStart`
  failed there. `QueryStart` alone still runs, or the server stopped: the outcome is
  unknown.
- A statement with no row was not run, unless the log has no data: a profile with
  `log_queries = 0` (ModHouse does not force it), no grant on `system.query_log`, a
  host that does not answer, rows older than the TTL of the log.
- An `ALTER` of a replicated table `ON CLUSTER` is run by one replica of each shard,
  a different one from run to run. The other replicas have no row and still get the
  change: a missing row there proves nothing. The queue above tells per host.
- An `INSERT` logs two rows since 26.8 (`Insert`, `AsyncInsertFlush`).
- The database is named, not `currentDatabase()`: without the analyzer that is the
  default database of each remote host, and the rows of the other hosts are dropped.
- The query leaves out the columns `query` and `exception`: they hold the values of the
  variables (passwords). Read statement N in the file: the statements of a section
  count from 1, separated by `;` (comments do not count); the error of the failed one
  names its line too. `exception_text` of the queue can repeat a statement too.

```sql
-- mutations: a backfill that has not finished
SELECT hostName() AS host, table, mutation_id, create_time, parts_to_do, latest_fail_reason
FROM clusterAllReplicas({cluster:String}, system.mutations)
WHERE database = {database:String} AND NOT is_done
ORDER BY create_time, host
```

The `QueryFinish` of an `ALTER … UPDATE` or `DELETE` only queued the mutation; it
runs in the background. A mutation that fails retries forever: `latest_fail_reason`
says why, `KILL MUTATION WHERE database = '…' AND mutation_id = '…'` stops it.

**3. Decide.** `install` runs the migration again from its first statement; after an
`unknown` event it first waits for the distributed DDL of the database to finish. When
every statement that ran is idempotent ([POLICY.md](POLICY.md#versioned-migrations)), run
it.

When a statement without an idempotent form already ran (`INSERT … SELECT`, `RENAME`,
`EXCHANGE`, a backfill without a guard in its `WHERE`), fix the migration first: a pending
migration may be edited, its checksum counts once it is applied. Remove the statements
that ran, or guard them. Where the migration is already applied (a staging database),
`install` then refuses the edited file: `reapply` where rollback is allowed.

**4. Run `install` again.**

**5. Check the result, do not trust it.** `IF NOT EXISTS` makes a repeat safe, and it
also skips an object that exists with another definition. `install` verifies that the
objects exist. To compare their definitions, install the same commit into another
database and run `modhouse diff --source <database> --target <that database>`.

## A lock left behind

A run that dies (killed, out of memory, its node lost) leaves its lock behind. The
next run takes it over once its heartbeat is older than `lock.ttl` (2 minutes by
default), when `lock.timeout` is above `lock.ttl`, as by default: nothing to do. To free
it at once, or when the next run cannot take it over (`lock.timeout` below `lock.ttl`,
the clocks of the servers apart), look at it and free it by hand. On a cluster, in the
table `modhouse_lock`:

```sql
SELECT owner, heartbeat_at FROM modhouse_lock;   -- host:pid:run_id of the holder
ALTER TABLE modhouse_lock DELETE WHERE name = 'migrate';
```

On a single server, in the newest generation `modhouse_lock_g<N>` (mark it released;
never drop it, [STATE_TABLES.md, "Single server"](../spec/STATE_TABLES.md#single-server)):

```sql
SELECT name, comment FROM system.tables           -- comment: host:pid:run_id of the holder
WHERE database = currentDatabase() AND startsWith(name, 'modhouse_lock_g');
SELECT max(at), max(released) FROM modhouse_lock_g7;   -- the newest: its last heartbeat
INSERT INTO modhouse_lock_g7 (released) VALUES (1);
```

Make sure the holder is gone first: a run that still holds the lock stops with
`lock_lost` at its next statement, and a statement it already sent keeps running.

## Before merging

- The migration ran locally twice: `modhouse rollback` (or a failure halfway) and
  `modhouse install` again.
- `modhouse check` against the target branch passes (lint, consistency, install, test).
- Long mutations, copies and stream pauses are announced to the people who run the
  environments.
