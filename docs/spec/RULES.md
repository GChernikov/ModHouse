# Rules

ModHouse checks a project before it reaches a database: the files, the facts the server
gave `schema refresh` (`schema.lock`), and, in `modhouse check`, a scratch install. This
page lists every check: what it protects, when it runs, why it exists, how to configure
it and how to make an exception, with an example that the CI of ModHouse runs as it is
written.

## How the checks work

- **Two kinds.** A **project error** is certain to fail or to give a wrong result: it
  has no level and no exception, and `lint`, `check`, `plan`, `install`, `adopt` and
  `reapply` stop on one before any change; naming one under `rules:` is a config error.
  A **rule** is everything else: the server would run the statement, but the project
  is probably wrong. "What the server can execute is a rule."
- **Levels.** A rule has one setting, its level, in `rules:` of `modhouse.yaml`:
  `error` fails `lint` and `check` (exit 2), `warning` is reported and fails nothing,
  `disabled` turns it off (not `off`: YAML 1.1 reads it as `false`). A level may come
  from the environment: `aggregate_target: "${MODHOUSE_MODEL_CHECKS}"`. A rule with
  parameters takes them next to its level:

  ```yaml
  rules:
    naming: error
    single_writer:
      level: error
      scope: raw
  ```

- **Rules never stop a deployment.** They run in `lint` and `modhouse check`, never in
  `install` or another command that changes a database.
- **The base branch.** Some rules compare with it and run only with `lint --base-ref` and
  `modhouse check`: `migration_order`, `destructive_change`, `alter_of_templated_object`,
  `rename_of_view_source` and `materialize_after_add`.
- **Facts of the server.** No rule reads SQL to find a reference: what an object reads,
  its kind, engine and what it aggregates come from `schema.lock`, which `schema refresh`
  wrote on a real ClickHouse; a reference the server did not confirm is skipped with a
  note.
- **Exceptions** always carry a reason: `allow` of an object in `objects` of its
  `module.yaml` ([MODULE_FORMAT.md, "Exceptions"](MODULE_FORMAT.md#exceptions)), or `-- +modhouse allow <rule>:
  <reason>` on a statement of a migration. There is no level per object. Only the
  selected modules and their dependencies are checked.

## How the examples run

Each check has an example: a small project in a `txtar` block (its files after
`-- <path> --` lines, `base/` the state of the base branch) and, before them, the
commands as in a terminal: each `$ modhouse …` followed by what it prints on stdout, and
`[exit N]` when its exit code is not 0. The CI of ModHouse runs every example as it is
written (`e2e/examples_e2e_test.go`): in a git repository whose branch `main` holds `base/`
(or the project itself), on a database of its own (`MODHOUSE_DSN`), on every ClickHouse
release of the matrix in the topology of its `modhouse.yaml` (single unless it says
otherwise), on servers of the default configuration. Only stdout and the exit code are
compared: what `schema refresh` and `install` log goes to stderr. An example holds no
`schema.lock`: `schema refresh` writes it on the server.

## All checks

| Check | Default level | Group |
|---|---|---|
| [`migration_order`](#migration_order) | `error` | [Migrations](#migrations) |
| [`schema_lock_current`](#schema_lock_current) | `error` | [Migrations](#migrations) |
| [`destructive_change`](#destructive_change) | `error` | [Migrations](#migrations) |
| [`idempotent_ddl`](#idempotent_ddl) | `error` | [Migrations](#migrations) |
| [`non_idempotent_statement`](#non_idempotent_statement) | `warning` | [Migrations](#migrations) |
| [`empty_migration`](#empty_migration) | `warning` | [Migrations](#migrations) |
| [`hidden_secret`](#hidden_secret) | `error` | [Migrations](#migrations) |
| [`placeholder_place`](#placeholder_place) | `error` | [Migrations](#migrations) |
| [`alter_of_templated_object`](#alter_of_templated_object) | `error` | [Migrations](#migrations) |
| [`rename_of_view_source`](#rename_of_view_source) | `error` | [Migrations](#migrations) |
| [`materialize_after_add`](#materialize_after_add) | `warning` | [Migrations](#migrations) |
| [`down_roundtrip`](#down_roundtrip) | `warning` | [Migrations](#migrations) |
| [`on_cluster`](#on_cluster) | `error` | [The cluster and streams](#the-cluster-and-streams) |
| [`one_view_per_stream`](#one_view_per_stream) | `warning` | [The cluster and streams](#the-cluster-and-streams) |
| [`mv_on_replace_rmv`](#mv_on_replace_rmv) | `error` | [The cluster and streams](#the-cluster-and-streams) |
| [`duplicate_stream_group`](#duplicate_stream_group) | `warning` | [The cluster and streams](#the-cluster-and-streams) |
| [`dict_query_qualified`](#dict_query_qualified) | `warning` | [The cluster and streams](#the-cluster-and-streams) |
| [`module_visibility`](#module_visibility) | `error` | [Boundaries of modules](#boundaries-of-modules) |
| [`no_foreign_writes`](#no_foreign_writes) | `error` | [Boundaries of modules](#boundaries-of-modules) |
| [`module_dependencies`](#module_dependencies) | `error` | [Boundaries of modules](#boundaries-of-modules) |
| [`naming`](#naming) | `disabled` | [The data model](#the-data-model) |
| [`layer_order`](#layer_order) | `disabled` | [The data model](#the-data-model) |
| [`aggregate_target`](#aggregate_target) | `disabled` | [The data model](#the-data-model) |
| [`stream_consumed`](#stream_consumed) | `disabled` | [The data model](#the-data-model) |
| [`stream_errors`](#stream_errors) | `disabled` | [The data model](#the-data-model) |
| [`single_writer`](#single_writer) | `disabled` | [The data model](#the-data-model) |
| [`unread_objects`](#unread_objects) | `disabled` | [The data model](#the-data-model) |
| [`public_documented`](#public_documented) | `disabled` | [The data model](#the-data-model) |
| [`public_tested`](#public_tested) | `disabled` | [The data model](#the-data-model) |
| [`public_contract`](#public_contract) | `disabled` | [The data model](#the-data-model) |
| [`section_markers`](#section_markers) | project error | [The project](#the-project) |
| [`unclosed_quote_or_comment`](#unclosed_quote_or_comment) | project error | [The project](#the-project) |
| [`module_graph`](#module_graph) | project error | [The project](#the-project) |
| [`schema_lock`](#schema_lock) | project error | [The project](#the-project) |
| [`migration_names`](#migration_names) | project error | [The project](#the-project) |
| [`unique_versions`](#unique_versions) | project error | [The project](#the-project) |
| [`migration_aliases`](#migration_aliases) | project error | [The project](#the-project) |
| [`file_object_name`](#file_object_name) | project error | [The project](#the-project) |
| [`module_prefix`](#module_prefix) | project error | [The project](#the-project) |
| [`variables`](#variables) | project error | [The project](#the-project) |
| [`unique_object_names`](#unique_object_names) | project error | [The project](#the-project) |
| [`no_set`](#no_set) | project error | [The project](#the-project) |
| [`module_objects`](#module_objects) | project error | [The project](#the-project) |
| [`file_encoding`](#file_encoding) | `warning` | [The project](#the-project) |
| [`test_layout`](#test_layout) | `error` | [The project](#the-project) |

## Migrations

What a migration does to a database that already runs: its order, its safety on a re-run, the data it destroys, and what `schema refresh` must be able to write back.

### `migration_order`

**Default level:** `error` · **Runs in:** `lint --base-ref` and `modhouse check` (it compares with the base branch)

**Checks.** The migrations added since the base branch are newer than the newest migration of their module there.

**Why.** Two branches can each add a migration; the older one merged second would be refused by `install` (exit 2) wherever the newer one already ran, and the deploy would stop.

**Exceptions.** None: give the migration a version newer than the base (the message suggests one).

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

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** Every migration of a module is included by its `schema.lock` (its `migration` is the newest one): a newer migration means `schema refresh` was not run.

**Why.** A forgotten refresh is found in seconds, without a server, before `check` reports the schema as inconsistent.

**Exceptions.** None: run `schema refresh`.

Example coming soon.

### `destructive_change`

**Default level:** `error` · **Runs in:** `lint --base-ref` and `modhouse check` (it compares with the base branch)

**Checks.** A migration added since the base branch that drops a table (not a view), drops a column, truncates a table or creates a table again carries `-- +modhouse allow destructive_change: <reason>`.

**Why.** Losing data must be a decision someone wrote down, visible in the review of the pull request. `install` does not refuse such a migration and `plan` lists it.

**Exceptions.** The marker `-- +modhouse allow destructive_change: <reason>` on the statement is the way to say it is intended.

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

### `idempotent_ddl`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** `CREATE` and `DROP` of tables, views, materialized views and dictionaries, and `ALTER … ADD / DROP COLUMN, INDEX, PROJECTION`, use `IF [NOT] EXISTS`.

**Why.** ClickHouse has no transactions: a migration that fails in the middle is run again from its first statement, which must not fail on what the first run made.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow idempotent_ddl: <reason>`.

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

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** No `RENAME`, `EXCHANGE` or `INSERT` in a migration.

**Why.** They have no idempotent form: a re-run after a failure fails, swaps the tables back, or inserts the rows twice. A backfill or a swap may be right; the warning asks to make its re-run safe.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow non_idempotent_statement: <reason>`.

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

### `empty_migration`

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A migration has a statement in its Up section.

**Why.** A migration without one is journaled as applied and changes nothing: usually a forgotten body. A missing Down is not reported (it only stops `rollback`).

**Exceptions.** None: give the migration its statement, or remove the file.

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

### `hidden_secret`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** No string of a `CREATE` or an `ALTER` is `'[HIDDEN]'`.

**Why.** The server shows `[HIDDEN]` instead of a password or another secret, and from 26.11 instead of the value of an argument of a parameterised view (`pv(n = '[HIDDEN]')`); a dump of a live database writes it so: executed, it would store `[HIDDEN]` as the password, or pass it as the argument. A rule, not a project error, because the server runs the statement.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow hidden_secret: <reason>`.

```txtar
$ modhouse lint
shop/migrations/20260101000000_partners.sql:3: '[HIDDEN]' is what the server shows instead of a secret or of an argument of a parameterised view, not the value: write the placeholder of the secret (e.g. PASSWORD '${CLICKHOUSE_PASSWORD}') or the argument [hidden_secret]
1 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
-- modules/shop/module.yaml --
-- modules/shop/migrations/20260101000000_partners.sql --
-- +modhouse up
CREATE TABLE IF NOT EXISTS partners (id UInt64, name String)
ENGINE = MySQL('mysql:3306', 'crm', 'partners', 'reader', '[HIDDEN]');
```

### `placeholder_place`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** In a module with `schema/`, every `${VAR}` of a `CREATE` or of an `ALTER TABLE` that changes the definition stands in a place where a placeholder may stand ([MODULE_FORMAT.md, "Where a placeholder may stand"](MODULE_FORMAT.md#where-a-placeholder-may-stand)): the value of a setting of a table, the TTL of a table, an argument of an engine that names a resource of the environment, a key of the `SOURCE` of a dictionary, or the database variable anywhere. Schema files and both sections of migrations are checked; data statements (`INSERT`, a mutation) and access statements are not.

**Why.** `schema refresh` writes a placeholder back into the file and the lock by its place, whatever its value; it has no way to know where a placeholder stood anywhere else, so it refuses one there before anything is installed (exit 2, `refresh_refused`). A module without `schema/` is never refreshed, so it is not checked.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow placeholder_place: <reason>`. An exception silences `lint` only: `schema refresh` still refuses the placeholder.

```txtar
$ modhouse schema refresh --base-ref main
[exit 2]
$ modhouse lint
shop/module.yaml: module has schema files but no schema.lock; run modhouse schema refresh [schema_lock]
shop/schema/orders.sql:1: ${TOPIC_PREFIX} stands where schema refresh cannot write it back: a placeholder may stand only in the value of a setting of a table, the TTL of a table, an argument of an engine that names a resource of the environment (a cluster, an address, a user, a password), a key of the SOURCE of a dictionary (host, port, user, password, db, url) or as the database variable (dump.database_var); move the value into a named collection, a dictionary or a Distributed table, or write the value itself [placeholder_place]
2 error(s), 0 warning(s) in 1 module(s)
[exit 2]
-- modhouse.yaml --
test_environment: true
vars:
  TOPIC_PREFIX: dev_
-- modules/shop/module.yaml --
-- modules/shop/schema/orders.sql --
CREATE TABLE IF NOT EXISTS orders (order_id UInt64, topic String DEFAULT '${TOPIC_PREFIX}orders')
ENGINE = MergeTree ORDER BY order_id;
```

### `alter_of_templated_object`

**Default level:** `error` · **Runs in:** `lint --base-ref` and `modhouse check` (it compares with the base branch)

**Checks.** An object the new migrations change has no placeholder that `schema refresh` cannot put back by position: in a `CREATE … AS`, a `REPLACE TABLE` or an `ATTACH`, or in a place other than a string literal or the value of a setting (`INTERVAL ${N} DAY`).

**Why.** It guards a limit of ModHouse, not of the model: `schema refresh` writes the placeholders back into the file by their position, and could not here.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow alter_of_templated_object: <reason>`.

Example coming soon.

### `rename_of_view_source`

**Default level:** `error` · **Runs in:** `lint --base-ref` and `modhouse check` (it compares with the base branch)

**Checks.** The migrations added since the base branch do not `RENAME TABLE` a table that materialized views fire on (by `fires_on` of `schema.lock`).

**Why.** After such a rename the inserts into the table are lost with no error: up to 26.3 the views stay with the old name, on 26.10 neither table fires them. `EXCHANGE TABLES` or `CREATE OR REPLACE TABLE` keep the views on the name.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow rename_of_view_source: <reason>`.

Example coming soon.

### `materialize_after_add`

**Default level:** `warning` · **Runs in:** `lint --base-ref` and `modhouse check` (it compares with the base branch)

**Checks.** An index or projection the new migrations add (`ADD INDEX`, `ADD PROJECTION`) is also materialized by them (`MATERIALIZE INDEX` / `PROJECTION` of the same table and name).

**Why.** The server accepts the `ADD` alone, and the index covers only the parts written after it until they merge: queries over the existing data do not use it.

**Exceptions.** Allowed for a table by `allow` in `objects` of its `module.yaml` (for a large table whose mutation is planned apart). A table the new migrations create is not checked.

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

### `down_roundtrip`

**Default level:** `warning` · **Runs in:** `check consistency` and `modhouse check`

**Checks.** For a module whose migrations added since the base branch all have a Down section, their Down sections bring the schema back to the base, and the migrations then bring it forward to HEAD again.

**Why.** A Down that does not undo its Up makes a `rollback` leave a schema nobody declared. The schema only, no data; a module with a new migration without Down is not checked.

**Exceptions.** None per module: the level decides (`warning` reports, `error` fails).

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

## The cluster and streams

What ClickHouse does differently on a cluster and with streaming engines, refreshable views and dictionaries.

### `on_cluster`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`, in cluster topology only

**Checks.** Statements of schema files and migrations whose verb accepts `ON CLUSTER` have it.

**Why.** Without it a statement changes the replica it runs on only. A refreshable view lives on one replica and takes no `ON CLUSTER`.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml` (also for the statements of migrations about it), or for a statement by `-- +modhouse allow on_cluster: <reason>`.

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

### `one_view_per_stream`

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A lazy streaming source (Kafka, FileLog, S3Queue, …) is read by at most one materialized view, by the `fires_on` edges of `schema.lock`.

**Why.** The source starts reading as soon as one view is ready: the views created later miss its backlog on a fresh install, and a view dropped and created again misses what the others consume meanwhile. Read the stream with one view into a table and attach the others to that table.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** No materialized view fires on the target of a refreshable view without `APPEND`.

**Why.** Each refresh exchanges a new table with the target: the inserts never reach it, and the view receives nothing.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** Two Kafka tables do not read one topic of one broker list in one consumer group.

**Why.** Kafka gives each message of a group to one consumer: the two tables silently share the messages. During a move to a new table it can be on purpose.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** Every table in the `QUERY` of a ClickHouse source of a dictionary names its database.

**Why.** The server looks an unqualified table up in the default database of the user of the source: the dictionary loads only for a user whose default database matches. A project whose dictionaries are read by several users sets `error`.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

Example coming soon.

## Boundaries of modules

Who may change and read which objects: the ownership of modules.

### `module_visibility`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** The `exposes` list and the entries of `objects` of a module name its own objects, and no module depends on a module with `exposes: []` (a closed module).

**Why.** The lists are what `module_dependencies` checks the reads against: a name that is not the module's own would make the boundary say nothing.

**Exceptions.** None: correct the list.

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

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** The statements of a module (schema files and migrations) do not create, alter, drop, truncate, insert into, delete from, update, rename, exchange, attach or detach the objects of another module. A pause of a stream is not a change: a `DETACH` of a materialized view over a stream (one that fires on a table of a streaming engine, by `schema.lock`) followed by an `ATTACH` of the same view later in the same section. A `DETACH` or `ATTACH` of such a view on its own is a change, and its message says how to pause it.

**Why.** A module changes only what it owns: a change of another module's object belongs in that module, reviewed by its owners. Objects of other databases are not checked. A pause changes nothing: while the view is detached the messages wait in the broker, and the attach resumes the stream where it stopped. A module pauses the stream that fills its source while it re-creates a materialized view of its own, so that the view misses no insert ([playbook](../guides/MIGRATION_PLAYBOOK.md#change-the-query-of-a-materialized-view)); its own migration is the only place for it, as `install` applies the migrations module by module.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`, or for a statement of a migration by `-- +modhouse allow no_foreign_writes: <reason>`.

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

### `module_dependencies`

**Default level:** `error` · **Runs in:** `modhouse test` and `modhouse check`, on the installed database

**Checks.** An object depends only on its own module and the modules it declares in `depends_on`, and of those only on the objects their `exposes` lists name, by the dependencies the server reports.

**Why.** An undeclared dependency breaks when the other module changes or is not installed in an environment; reading a private object ties a module to what its owners may change at any time.

**Exceptions.** `warning` reports the cases as `WARN` without failing, `disabled` drops them.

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

## The data model

The shape of the model: names, layers and the facts the server gives. Disabled by default, so that a takeover of an existing schema is not noisy; a new project turns them on (`examples/starter`).

### `naming`

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** Names match the pattern of `naming` for their engine, else their role (stream, raw), else their kind, after the module prefix; a name with the pattern of something the object is not is refused. Its parameter `forbidden` refuses the names of leftovers in schema files (`tmp_*`, `*_old`, …) even without patterns.

**Why.** A name that says what an object is (`v_`, `mv_`, `dict_`, `raw_`) makes the model readable and lets the other checks find roles.

**Parameters.** `naming` in `modhouse.yaml`: `standard: recommended` or own patterns by engine, role and kind; `forbidden` (default `tmp_*`, `bak_*`, `*_old`, `*_copy`, `*_bak`, `*_tmp`).

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** An object reads only the layers its own may read: by default its own and every earlier one in `order`, by the references of `schema.lock` the server confirmed. A name prefix and a folder that promise another layer than the object gets are violations too.

**Why.** Data flows one way, from raw to marts: a read against it makes a layer depend on a later one, so a change downstream breaks upstream.

**Parameters.** `layers` in `modhouse.yaml`: `standard: recommended`, or `order`, `prefixes`, `reads`, `require`, `public`, `other_databases` ([CONFIG.md](CONFIG.md)).

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A materialized view whose outer query aggregates writes into an aggregating engine (`*AggregatingMergeTree`, `*SummingMergeTree`), or into a `*ReplacingMergeTree` when it only picks rows (the latest state per key). Refreshable views, sinks, pass-throughs and Distributed targets are not checked.

**Why.** A materialized view aggregates each insert separately: into a plain MergeTree the rows of one key are never merged, and the totals are wrong.

**Parameters.** `engines`: more engines to accept as aggregating.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A stream that is a source is read by a materialized view.

**Why.** A stream nobody reads consumes nothing: its messages pile up in the broker.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

### `stream_errors`

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A stream that is a source sets its error mode (`kafka_handle_error_mode`, …) to anything but `default`, and skips no broken messages (`kafka_skip_broken_messages` other than 0 is a violation of its own). In mode `stream` each view of the stream reads `_error`.

**Why.** In mode `default` a broken message stops the stream; skipped messages are dropped and kept nowhere. Mode `stream` hands a bad message to the views as a row with the error in `_error`, to be kept and filtered.

**Parameters.** `engines` (`Kafka`, `RabbitMQ`, `NATS`, `FileLog`).

**Exceptions.** Allowed for a stream by `allow` in `objects` of its `module.yaml` (a stream that may lose messages).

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

### `single_writer`

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A table (not a sink or pass-through) is the target of at most one view. With `scope: raw`, only a raw table, written by a view over a stream, is checked.

**Why.** Two writers mix their rows in one table, and neither owns its shape. A deliberate union is an exception that says why.

**Parameters.** `scope`: `all` or `raw` (`all`).

**Exceptions.** Allowed for a table by `allow` in `objects` of its `module.yaml` (a deliberate union).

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

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A table or dictionary of a layer before the last, not public, not a source, sink or pass-through, is read by something of the project (a confirmed reference). Needs a lock in every module.

**Why.** An object built and read by nothing costs storage and inserts for no use. An application that reads it is invisible to the project: say so with an exception or a public layer.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml` (one read from outside).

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

### `public_documented`

**Default level:** `disabled` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** A table, view or dictionary of a public layer has a `COMMENT`, and so does each of its columns.

**Why.** A public object is read by people and applications outside the model: its meaning should travel with it.

**Parameters.** `columns` (`true`): `false` checks the objects only.

**Exceptions.** Allowed for an object by `allow` in `objects` of its `module.yaml`.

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

**Default level:** `disabled` · **Runs in:** `modhouse check` (its tests); `lint` only notes it

**Checks.** A table, view or dictionary of a public layer has a contract by its name, or a contract of a consumer reads it (as `system.query_log` of its `DESCRIBE` says).

**Why.** A public object without a contract can change under its readers unnoticed.

**Exceptions.** None per object: give the object a contract, or move it out of the public layers; the level decides.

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

**Default level:** `disabled` · **Runs in:** `check consistency` and `modhouse check`

**Checks.** A public object keeps its columns between the base branch and HEAD: none dropped or renamed, no type changed except to `Nullable(T)`, to or from `LowCardinality(T)` or a change in `allow`, and it is not dropped; read from `system.columns` of both installs.

**Why.** Readers of a public object rely on its columns: breaking them must be said in the migration.

**Parameters.** `allow`: type changes accepted, as `"<from> -> <to>"` patterns (e.g. `"UInt32 -> UInt64"`).

**Exceptions.** A migration added since the base marks the change: `-- +modhouse breaking <object>[, <object>…]: <reason>`.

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

## The project

The files of the project are what ModHouse can read: mostly project errors.

### `section_markers`

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** The section markers of every SQL file (`-- +modhouse up`, `-- +goose Down`, …) are well formed, and its exceptions (`-- +modhouse allow <rule>: <reason>`) stand on a statement of a migration, name rules that exist and give a reason.

**Why.** A mistyped Down marker is read as part of Up: the Down statements would run during a deployment.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** No string, quoted identifier, heredoc or block comment runs to the end of an SQL file.

**Why.** The server would fail the statement in the middle of a deployment (code 62), after the statements before it were applied.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** Every `depends_on` names a module of the project; the dependencies have no cycle; no two modules share a name.

**Why.** The order of an install follows the graph of modules: without a valid graph there is no order.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** `schema.lock` of a module lists every object of its schema files and nothing else.

**Why.** An install replays the lock: an object missing from it would not be created. `schema refresh` writes the lock.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** Every file of `migrations/` is named `<version>_<description>.sql`.

**Why.** A file with another name would be taken for a migration, or silently skipped.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** The version of a migration is unique across all modules of the project.

**Why.** The journal and the order of a run identify a migration by its version: two of one version cannot be told apart.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** An alias of a migration is one word, written once and unique in the project.

**Why.** Commands that take a migration (`rollback`, `reapply`) accept its alias: one alias must name one migration.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** A schema file creates the object its name says.

**Why.** `schema refresh` writes an object back into the file of its name: a file that creates another object would be overwritten with the wrong one.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** The objects of a module with a `prefix` start with it.

**Why.** The prefix says whose an object is: verify and the boundaries of modules rely on it.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** Every `${VAR}` is well formed and defined (in `vars` of the configuration or the environment).

**Why.** An undefined variable would expand to nothing and the statement would run with a wrong value.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** An object name is declared once: in one module and one file, with no twin that differs only in case, and not the name of a state table.

**Why.** The second `CREATE … IF NOT EXISTS` of a name does nothing: one of the two definitions would silently lose.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** No SQL file has a `SET` statement.

**Why.** Statements run one by one through a pool of connections: a session setting may not reach the next statement, and may leak into later ones. Settings belong in `connection.settings` or the `SETTINGS` of a statement.

**Exceptions.** No exception: a project error is always wrong.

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

**Default level:** project error · **Runs in:** `lint`, `check`, `plan`, `install`, `adopt` and `reapply`, before any change

**Checks.** Every entry of `objects` in a `module.yaml` allows rules by name with a reason, places its objects as the topology can (nothing in a Replicated database), and no two entries place one object differently.

**Why.** An exception without a reason, or a placement the server cannot give, would hide a problem instead of explaining it.

**Exceptions.** No exception: a project error is always wrong.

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

### `file_encoding`

**Default level:** `warning` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** Every SQL file of a module is valid UTF-8.

**Why.** The server executes a statement with bytes that are not UTF-8 in a literal and stores them as they are: the data is garbled without an error. It is a rule, not a project error, because the server runs the statement.

**Exceptions.** For a schema file, `allow` of its object in `objects` of its `module.yaml`; none for a migration.

No example: a file that is not valid UTF-8 cannot be shown on this page.

### `test_layout`

**Default level:** `error` · **Runs in:** `lint` and the first step of `modhouse check`

**Checks.** The files of `tests/` are where the tests format expects them ([TESTS_FORMAT.md](TESTS_FORMAT.md)): contracts, scenarios, the folders of consumers, the tests of migrations.

**Why.** A file in the wrong place is never run: a test that does not run looks like a test that passes.

**Exceptions.** None: move the file where the format expects it, or remove it.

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
