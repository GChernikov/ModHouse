# Rules

Status: specification for v0.1; the page of every rule is being written (ROADMAP, stage S).
What a check does, its default level and its parameters are in
[CONFIG.md](CONFIG.md#rules) and [DESIGN.md](../DESIGN.md#validation-rules) until then.

Each check has a section here, with an example: a small project in a `txtar` block (its
files after `-- <path> --` lines, `base/` the state of the base branch) and, before them, the
commands as in a terminal: each `$ modhouse …` followed by what it prints on stdout, and
`[exit N]` when its exit code is not 0. The CI of modhouse runs every example as it is
written (`e2e/examples_e2e_test.go`): in a git repository whose branch `main` holds `base/`
(or the project itself), on a database of its own (`MODHOUSE_DSN`), on every ClickHouse
release of the matrix in the topology of its `modhouse.yaml` (single unless it says
otherwise), on servers of the default configuration (`modhouse check` lists the settings
of a profile that changes them). Only stdout and the exit code are compared: what `schema refresh` and `install`
log goes to stderr. An example holds no `schema.lock`: `schema refresh` writes it on the
server.

## Project errors

What is certain to fail or to give a wrong result: no level, and `lint`, `check`, `plan`,
`install`, `adopt` and `reapply` stop on one before any change.

### `section_markers`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:3: unknown annotation -- +modhouse dwon: want up, down, statement begin, statement end, alias, breaking or allow [section_markers]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- +modhouse dwon
DROP TABLE IF EXISTS orders;
```

### `unclosed_quote_or_comment`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:2: unclosed quote: 'new) ENGINE = MergeTree ORDER BY day; runs to the end of the file [unclosed_quote_or_comment]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, status String DEFAULT 'new) ENGINE = MergeTree ORDER BY day;
```

### `module_graph`

```txtar
$ modhouse lint
reports/module.yaml: reports depends on unknown module shop [module_graph]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/reports/module.yaml --
depends_on: [shop]
-- modules/reports/migrations/20260101000000_daily.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS daily (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

### `schema_lock`

```txtar
$ modhouse lint
shop/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

### `migration_names`

```txtar
$ modhouse lint
shop/migrations/orders.sql: invalid migration name "orders.sql": expected <version>_<description>.sql, the version up to 14 digits (YYYYMMDDHHMMSS) [migration_names]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

### `unique_versions`

```txtar
$ modhouse lint
reports/migrations/20260101000000_daily.sql: migration version 20260101000000 is also used by shop/migrations/20260101000000_orders.sql [unique_versions]
shop/migrations/20260101000000_orders.sql: migration version 20260101000000 is also used by reports/migrations/20260101000000_daily.sql [unique_versions]
2 error(s), 0 warning(s) in 2 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/reports/module.yaml --
depends_on: [shop]
-- modules/reports/migrations/20260101000000_daily.sql --
-- +modhouse up
CREATE VIEW IF NOT EXISTS daily AS SELECT day, sum(amount) AS amount FROM orders GROUP BY day;
```

### `migration_aliases`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql: alias 001_orders.sql is also used by shop/migrations/20260102000000_orders_status.sql [migration_aliases]
shop/migrations/20260102000000_orders_status.sql: alias 001_orders.sql is also used by shop/migrations/20260101000000_orders.sql [migration_aliases]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse alias 001_orders.sql
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260102000000_orders_status.sql --
-- +modhouse alias 001_orders.sql
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status String;
```

### `file_object_name`

```txtar
$ modhouse lint
shop/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
shop/schema/orders.sql:1: creates order, but the file name requires orders [file_object_name]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS order (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

### `module_prefix`

```txtar
$ modhouse lint
reports/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
reports/schema/daily_revenue.sql:1: object daily_revenue does not start with the module prefix "reports__" [module_prefix]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/reports/module.yaml --
prefix: reports__
-- modules/reports/schema/daily_revenue.sql --
CREATE TABLE IF NOT EXISTS daily_revenue (day Date, revenue UInt64) ENGINE = SummingMergeTree ORDER BY day;
```

### `variables`

```txtar
$ modhouse lint
shop/migrations/20260101000000_kafka_orders.sql:4: variable ${KAFKA_BROKERS} is not defined in vars [variables]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_kafka_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS kafka_orders (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow';
```

### `unique_object_names`

```txtar
$ modhouse lint
crm/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
crm/schema/customers.sql:1: object customers is declared by modules crm, shop [unique_object_names]
shop/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
shop/schema/customers.sql:1: object customers is declared by modules crm, shop [unique_object_names]
4 error(s), 0 warning(s) in 2 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/schema/customers.sql --
CREATE TABLE IF NOT EXISTS customers (id UInt64, name String) ENGINE = MergeTree ORDER BY id;
-- modules/crm/module.yaml --
-- modules/crm/schema/customers.sql --
CREATE TABLE IF NOT EXISTS customers (id UInt64, email String) ENGINE = MergeTree ORDER BY id;
```

### `no_set`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:2: SET is not supported: statements are sent one by one through a connection pool, so the setting would not reliably reach the following statements and could leak into later queries; use the SETTINGS clause of the statement or connection.settings [no_set]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
SET allow_experimental_json_type = 1;
CREATE TABLE IF NOT EXISTS orders (id UInt64, payload JSON) ENGINE = MergeTree ORDER BY id;
```

### `module_objects`

```txtar
$ modhouse lint
shop/module.yaml: objects: orders: no_set is a project error, it cannot be allowed [module_objects]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
objects:
  orders:
    allow:
      no_set: the backfill sets max_threads
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

## Checks of the data model

Disabled by default; a project turns them on with a level.

### `naming`

```txtar
$ modhouse schema refresh --base-ref main
orders.sql (table)
orders_by_day.sql (view)
2 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/orders_by_day.sql:1: view orders_by_day does not match the naming pattern "v_*" of kind view [naming]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
naming:
  standard: recommended
rules:
  naming: error
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/orders_by_day.sql --
CREATE VIEW IF NOT EXISTS orders_by_day AS SELECT day, sum(amount) AS amount FROM orders GROUP BY day;
```

### `layer_order`

```txtar
$ modhouse schema refresh --base-ref main
core/orders.sql (table)
core/v_top_days.sql (view)
mart/mart_daily_revenue.sql (view)
3 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/core/v_top_days.sql:1: view v_top_days (layer core) reads mart_daily_revenue (layer mart, ref); layer core may read source, raw, staging, core [layer_order]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  layer_order: error
-- modules/shop/module.yaml --
-- modules/shop/schema/core/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE VIEW IF NOT EXISTS mart_daily_revenue AS
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day;
-- modules/shop/schema/core/v_top_days.sql --
CREATE VIEW IF NOT EXISTS v_top_days AS
SELECT day FROM mart_daily_revenue ORDER BY revenue DESC LIMIT 10;
```

### `aggregate_target`

```txtar
$ modhouse schema refresh --base-ref main
daily_revenue.sql (table)
mv_daily_revenue.sql (mv)
orders.sql (table)
3 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/mv_daily_revenue.sql:1: materialized view mv_daily_revenue aggregates (GROUP BY or an aggregate function in its outer query) but writes into daily_revenue (engine MergeTree): each insert block becomes partial rows that nothing merges; write into an engine of *AggregatingMergeTree, *SummingMergeTree (or add one to rules.aggregate_target.engines) [aggregate_target]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
rules:
  aggregate_target: error
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/daily_revenue.sql --
CREATE TABLE IF NOT EXISTS daily_revenue (day Date, revenue UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/mv_daily_revenue.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_daily_revenue TO daily_revenue AS
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day;
```

### `stream_consumed`

```txtar
$ modhouse schema refresh --base-ref main
kafka_orders.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/kafka_orders.sql:1: stream kafka_orders (engine Kafka) is read by no materialized view and written by none: nothing consumes it [stream_consumed]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
rules:
  stream_consumed: error
-- modules/shop/module.yaml --
-- modules/shop/schema/kafka_orders.sql --
CREATE TABLE IF NOT EXISTS kafka_orders (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow';
```

### `single_writer`

```txtar
$ modhouse schema refresh --base-ref main
movements.sql (table)
mv_orders.sql (mv)
mv_refunds.sql (mv)
orders.sql (table)
refunds.sql (table)
5 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/movements.sql:1: movements is written by 2 views (mv_orders, mv_refunds): if it is a union on purpose, allow single_writer for it in objects of module.yaml [single_writer]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
rules:
  single_writer: error
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/refunds.sql --
CREATE TABLE IF NOT EXISTS refunds (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/movements.sql --
CREATE TABLE IF NOT EXISTS movements (day Date, amount Int64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/mv_orders.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders TO movements AS
SELECT day, toInt64(amount) AS amount FROM orders;
-- modules/shop/schema/mv_refunds.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_refunds TO movements AS
SELECT day, -toInt64(amount) AS amount FROM refunds;
```

### `unread_objects`

```txtar
$ modhouse schema refresh --base-ref main
core/customers.sql (table)
core/orders.sql (table)
mart/mart_daily_revenue.sql (view)
3 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/core/customers.sql:1: table customers (layer core) is read by nothing in the project: drop it, or, if something outside reads it, allow it in objects of module.yaml: {customers: {allow: {unread_objects: <reason>}}} [unread_objects]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  unread_objects: error
-- modules/shop/module.yaml --
-- modules/shop/schema/core/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/core/customers.sql --
CREATE TABLE IF NOT EXISTS customers (id UInt64, name String) ENGINE = MergeTree ORDER BY id;
-- modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE VIEW IF NOT EXISTS mart_daily_revenue AS
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day;
```

### `stream_errors`

```txtar
$ modhouse schema refresh --base-ref main
kafka_orders.sql (table)
mv_orders.sql (mv)
orders.sql (table)
3 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/kafka_orders.sql:1: stream kafka_orders (engine Kafka) does not set kafka_handle_error_mode: one message it cannot parse stops its consumer; set it to 'stream' and keep the errors with a view over _error [stream_errors]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
rules:
  stream_errors: error
-- modules/shop/module.yaml --
-- modules/shop/schema/kafka_orders.sql --
CREATE TABLE IF NOT EXISTS kafka_orders (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow';
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (order_id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY order_id;
-- modules/shop/schema/mv_orders.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders TO orders AS
SELECT order_id, amount FROM kafka_orders;
```

### `public_documented`

```txtar
$ modhouse schema refresh --base-ref main
mart/mart_daily_revenue.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/mart/mart_daily_revenue.sql:1: table mart_daily_revenue of public layer mart has no COMMENT [public_documented]
shop/schema/mart/mart_daily_revenue.sql:1: table mart_daily_revenue of public layer mart: 1 column(s) without COMMENT (revenue) [public_documented]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  public_documented: error
-- modules/shop/module.yaml --
-- modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE TABLE IF NOT EXISTS mart_daily_revenue
(
    `day` Date COMMENT 'the day of the orders, UTC',
    `revenue` UInt64
)
ENGINE = SummingMergeTree
ORDER BY day;
```

### `public_tested`

```txtar
$ modhouse schema refresh --base-ref main
core/orders.sql (table)
mart/mart_daily_revenue.sql (view)
mart/mart_top_days.sql (view)
3 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse check --base-ref main
== lint: ok
note: checked by modhouse check: what the query of a consumer reads only the server tells [public_tested]
0 error(s), 0 warning(s) in 1 module(s)
== consistency: ok
shop: consistent (3 object(s))
1 module(s), 0 inconsistent
== install: ok
mode: fresh
shop: bootstrap
  schema: 3 object(s)
== test: failed
FAIL shop/public_tested/mart_top_days
    mart_top_days of a public layer has no contract and no contract reads it: add tests/contracts/mart_top_days.csv, or the query of a consumer that reads it
shop: 7 passed, 1 failed
8 case(s), 1 failed
error: tests failed
did not pass: test
[exit 2]
-- modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  public_tested: error
-- modules/shop/module.yaml --
-- modules/shop/schema/core/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE VIEW IF NOT EXISTS mart_daily_revenue AS
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day;
-- modules/shop/schema/mart/mart_top_days.sql --
CREATE VIEW IF NOT EXISTS mart_top_days AS
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day ORDER BY revenue DESC LIMIT 10;
-- modules/shop/tests/contracts/billing/revenue.sql --
SELECT day, revenue FROM mart_daily_revenue WHERE day >= {from:Date}
```

### `public_contract`

```txtar
$ modhouse schema refresh --base-ref main
mart/mart_daily_revenue.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse check consistency --base-ref main
shop: 1 problem(s)
  public contract: public object mart_daily_revenue: column orders (UInt64) is dropped or renamed; its readers break: keep it, or mark the migration that does it (-- +modhouse breaking mart_daily_revenue: <reason>)
1 module(s), 1 inconsistent
[exit 2]
-- modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  public_contract: error
-- base/modhouse.yaml --
test_environment: true
layers:
  standard: recommended
rules:
  public_contract: error
-- base/modules/shop/module.yaml --
-- base/modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE TABLE IF NOT EXISTS mart_daily_revenue (day Date, revenue UInt64, orders UInt64)
ENGINE = SummingMergeTree ORDER BY day;
-- modules/shop/module.yaml --
-- modules/shop/schema/mart/mart_daily_revenue.sql --
CREATE TABLE IF NOT EXISTS mart_daily_revenue (day Date, revenue UInt64, orders UInt64)
ENGINE = SummingMergeTree ORDER BY day;
-- modules/shop/migrations/20260201000000_daily_revenue_no_orders.sql --
-- +modhouse up
ALTER TABLE mart_daily_revenue DROP COLUMN IF EXISTS orders;
```

## Other rules

### `migration_order`

```txtar
$ modhouse lint --base-ref main
shop/migrations/20260201000000_orders_status.sql: migration 20260201000000 is older than 20260301000000, the latest migration of module shop at the base ref; rename the file to a version above 20260301000000, e.g. the current UTC time [migration_order]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- base/modhouse.yaml --
-- base/modules/shop/module.yaml --
-- base/modules/shop/migrations/20260301000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260301000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260201000000_orders_status.sql --
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status String;
```

### `schema_lock_current`

Example coming soon.

### `destructive_change`

```txtar
$ modhouse lint --base-ref main
shop/migrations/20260201000000_drop_note.sql:2: DROP COLUMN note of orders drops its values: if it is meant, say why on the line before it with -- +modhouse allow destructive_change: <reason> [destructive_change]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- base/modhouse.yaml --
-- base/modules/shop/module.yaml --
-- base/modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64, note String) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64, note String) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260201000000_drop_note.sql --
-- +modhouse up
ALTER TABLE orders DROP COLUMN IF EXISTS note;
-- modules/shop/migrations/20260202000000_drop_old.sql --
-- +modhouse up
-- +modhouse allow destructive_change: orders_old was copied into orders in 20260101000000
DROP TABLE IF EXISTS orders_old;
```

### `module_visibility`

```txtar
$ modhouse lint
shop/module.yaml: exposes lists v_orders, which is not an object of module shop [module_visibility]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
exposes: [orders, v_orders]
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
```

### `no_foreign_writes`

```txtar
$ modhouse lint
reports/migrations/20260102000000_orders_region.sql:2: ALTER changes orders of module shop: a module changes only its own objects; do it in module shop [no_foreign_writes]
1 error(s), 0 warning(s) in 2 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/reports/module.yaml --
depends_on: [shop]
-- modules/reports/migrations/20260102000000_orders_region.sql --
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS region String;
```

### `on_cluster`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:4: ALTER statement without ON CLUSTER [on_cluster]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
topology:
  mode: cluster
  cluster: main
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders ON CLUSTER main (day Date, amount UInt64)
ENGINE = ReplicatedMergeTree ORDER BY day;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status String;
```

### `idempotent_ddl`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:2: CREATE TABLE orders without IF NOT EXISTS [idempotent_ddl]
shop/migrations/20260101000000_orders.sql:3: ALTER TABLE orders ADD COLUMN without IF NOT EXISTS [idempotent_ddl]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
ALTER TABLE orders ADD COLUMN status String;
```

### `non_idempotent_statement`

```txtar
$ modhouse lint
shop/migrations/20260101000000_orders.sql:3: warning: INSERT has no idempotent form: if the file runs again after a failure, it inserts its rows twice [non_idempotent_statement]
0 error(s), 1 warning(s) in 1 module(s)
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
INSERT INTO orders SELECT day, amount FROM orders_old;
```

### `hidden_secret`

```txtar
$ modhouse lint
shop/migrations/20260101000000_partners.sql:3: '[HIDDEN]' is what the server shows instead of a secret, not the secret: write its placeholder (e.g. PASSWORD '${CLICKHOUSE_PASSWORD}') [hidden_secret]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_partners.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS partners (id UInt64, name String)
ENGINE = MySQL('mysql:3306', 'crm', 'partners', 'reader', '[HIDDEN]');
```

### `file_encoding`

No example: a file that is not valid UTF-8 cannot be shown on this page.

### `empty_migration`

```txtar
$ modhouse lint
shop/migrations/20260102000000_nothing.sql: warning: the migration has no statement in its Up section: it is journaled as applied and does nothing [empty_migration]
0 error(s), 1 warning(s) in 1 module(s)
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260102000000_nothing.sql --
-- +modhouse up
-- the backfill moved to the next release
```

### `test_layout`

```txtar
$ modhouse lint
shop/tests/contracts/billing/revenue.txt: not a file of a consumer: a consumer's folder holds <name>.sql, the query it runs, with an optional <name>.csv (name,type) and <name>.params (name,value), one level [test_layout]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/tests/contracts/billing/revenue.sql --
SELECT day, sum(amount) AS revenue FROM orders GROUP BY day
-- modules/shop/tests/contracts/billing/revenue.txt --
day,Date
revenue,UInt64
```

### `alter_of_templated_object`

Example coming soon.

### `rename_of_view_source`

Example coming soon.

### `materialize_after_add`

```txtar
$ modhouse lint --base-ref main
shop/migrations/20260201000000_orders_customer_index.sql:2: warning: ADD INDEX idx_customer on orders without MATERIALIZE INDEX idx_customer: the index covers only the parts written after it, and queries over the existing data do not use it until the parts merge; add ALTER TABLE orders MATERIALIZE INDEX idx_customer (a mutation that rewrites the parts: plan its duration on a large table), or allow the rule for the table in objects of module.yaml [materialize_after_add]
0 error(s), 1 warning(s) in 1 module(s)
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- base/modhouse.yaml --
-- base/modules/shop/module.yaml --
-- base/modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, customer_id UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260101000000_orders.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders (day Date, customer_id UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260201000000_orders_customer_index.sql --
-- +modhouse up
ALTER TABLE orders ADD INDEX IF NOT EXISTS idx_customer customer_id TYPE bloom_filter GRANULARITY 4;
```

### `one_view_per_stream`

```txtar
$ modhouse schema refresh --base-ref main
kafka_orders.sql (table)
mv_order_amounts.sql (mv)
mv_orders.sql (mv)
order_amounts.sql (table)
orders.sql (table)
5 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/kafka_orders.sql:1: warning: kafka_orders (engine Kafka) is read by 2 materialized views (mv_order_amounts, mv_orders): a streaming source starts reading as soon as one of its views is ready, so on an install with messages waiting the views created after the first one miss them, and a view dropped and re-created by a migration misses what the others consume meanwhile; read kafka_orders with one materialized view into a table and attach the others to that table [one_view_per_stream]
0 error(s), 1 warning(s) in 1 module(s)
-- modhouse.yaml --
test_environment: true
-- modules/shop/module.yaml --
-- modules/shop/schema/kafka_orders.sql --
CREATE TABLE IF NOT EXISTS kafka_orders (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow', kafka_handle_error_mode = 'stream';
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (order_id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY order_id;
-- modules/shop/schema/order_amounts.sql --
CREATE TABLE IF NOT EXISTS order_amounts (amount UInt64) ENGINE = MergeTree ORDER BY amount;
-- modules/shop/schema/mv_orders.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders TO orders AS
SELECT order_id, amount FROM kafka_orders WHERE _error = '';
-- modules/shop/schema/mv_order_amounts.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_order_amounts TO order_amounts AS
SELECT amount FROM kafka_orders WHERE _error = '';
```

### `mv_on_replace_rmv`

```txtar
$ modhouse schema refresh --base-ref main
big_customers.sql (table)
customer_totals.sql (table)
mv_big_customers.sql (mv)
orders.sql (table)
rmv_customer_totals.sql (rmv)
5 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/mv_big_customers.sql:1: materialized view mv_big_customers fires on customer_totals, which the refreshable view rmv_customer_totals replaces on every refresh (no APPEND): the rows reach a new table exchanged with customer_totals, so mv_big_customers receives nothing; read the source of rmv_customer_totals, or refresh it with APPEND [mv_on_replace_rmv]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (customer_id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY customer_id;
-- modules/shop/schema/customer_totals.sql --
CREATE TABLE IF NOT EXISTS customer_totals (customer_id UInt64, total UInt64) ENGINE = MergeTree ORDER BY customer_id;
-- modules/shop/schema/rmv_customer_totals.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS rmv_customer_totals REFRESH EVERY 1 HOUR TO customer_totals AS
SELECT customer_id, sum(amount) AS total FROM orders GROUP BY customer_id;
-- modules/shop/schema/big_customers.sql --
CREATE TABLE IF NOT EXISTS big_customers (customer_id UInt64) ENGINE = MergeTree ORDER BY customer_id;
-- modules/shop/schema/mv_big_customers.sql --
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_big_customers TO big_customers AS
SELECT customer_id FROM customer_totals WHERE total > 1000;
```

### `duplicate_stream_group`

```txtar
$ modhouse schema refresh --base-ref main
kafka_orders_reports.sql (table)
1 object(s) of reports written to modules/reports/schema, 0 unchanged kept verbatim
kafka_orders.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse lint
shop/schema/kafka_orders.sql:1: warning: Kafka table kafka_orders reads topic orders in consumer group shop like kafka_orders_reports: Kafka gives each message of a group to one consumer, so the tables silently share the messages; give each table its own kafka_group_name, unless a move to a new table is under way [duplicate_stream_group]
0 error(s), 1 warning(s) in 2 module(s)
-- modhouse.yaml --
test_environment: true
-- modules/shop/module.yaml --
-- modules/shop/schema/kafka_orders.sql --
CREATE TABLE IF NOT EXISTS kafka_orders (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow', kafka_handle_error_mode = 'stream';
-- modules/reports/module.yaml --
-- modules/reports/schema/kafka_orders_reports.sql --
CREATE TABLE IF NOT EXISTS kafka_orders_reports (order_id UInt64, amount UInt64)
ENGINE = Kafka
SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders',
    kafka_group_name = 'shop', kafka_format = 'JSONEachRow', kafka_handle_error_mode = 'stream';
```

### `dict_query_qualified`

Example coming soon.

### `down_roundtrip`

```txtar
$ modhouse schema refresh --base-ref main
orders.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse check consistency --base-ref main
shop: consistent (1 object(s))
  warning: down roundtrip: after Down, object orders differs from the schema of the base (- after Down, + the schema of the base)
      …
      (
          `day` Date,
    -     `amount` UInt64,
    -     `status` String DEFAULT 'new'
    +     `amount` UInt64
      )
      ENGINE = MergeTree
      …
  warning: down roundtrip: after Up again, object orders differs from the fresh install (- after Up again, + the fresh install)
      …
          `day` Date,
          `amount` UInt64,
    -     `status` String DEFAULT 'new'
    +     `status` LowCardinality(String) DEFAULT 'new'
      )
      ENGINE = MergeTree
      …
1 module(s), 0 inconsistent
-- modhouse.yaml --
test_environment: true
-- base/modhouse.yaml --
test_environment: true
-- base/modules/shop/module.yaml --
-- base/modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/migrations/20260201000000_orders_status.sql --
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new';

-- +modhouse down
ALTER TABLE orders MODIFY COLUMN IF EXISTS status String;
```

### `module_dependencies`

```txtar
$ modhouse schema refresh --base-ref main
v_daily_revenue.sql (view)
1 object(s) of reports written to modules/reports/schema, 0 unchanged kept verbatim
orders.sql (table)
v_orders.sql (view)
2 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
$ modhouse install
mode: fresh
shop: bootstrap
  schema: 2 object(s)
reports: bootstrap
  schema: 1 object(s)
$ modhouse test
shop: 3 passed, 0 failed
FAIL reports/dependencies/v_daily_revenue
    object v_daily_revenue of module reports depends on orders of module shop: shop does not expose orders
reports: 1 passed, 1 failed
5 case(s), 1 failed
[exit 2]
-- modhouse.yaml --
test_environment: true
-- modules/shop/module.yaml --
exposes: [v_orders]
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (day Date, amount UInt64) ENGINE = MergeTree ORDER BY day;
-- modules/shop/schema/v_orders.sql --
CREATE VIEW IF NOT EXISTS v_orders AS SELECT day, amount FROM orders;
-- modules/reports/module.yaml --
depends_on: [shop]
-- modules/reports/schema/v_daily_revenue.sql --
CREATE VIEW IF NOT EXISTS v_daily_revenue AS SELECT day, sum(amount) AS revenue FROM orders GROUP BY day;
```
