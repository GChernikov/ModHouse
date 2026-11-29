# Concepts

What ModHouse is made of, why each part exists, and how they work together. The
[Get started](GET_STARTED.md) page shows the commands; this page explains them.

## How it works

ModHouse is a command-line tool. It keeps no server and no database of its own: its
state is a few tables in your ClickHouse database, and everything else is files in git.

```text
 migrations/ ──schema refresh──▶ schema/ + schema.lock ──check──▶ pull request ──install──▶ environments
 (you write)                     (written on a real ClickHouse)   (rules, proof, tests)        (pending migrations,
                                                                                                lock, verify)
```

- **Migrations** are the changes you write by hand, in SQL, one file per change, with an
  optional Down section. They change the databases that already run.
- **`schema/`** is the schema as it is now, one file per object. You read it to know what
  a table looks like today, without replaying dozens of migrations; a fresh database is
  installed from it. `schema refresh` writes it.
- **`schema.lock`** records what the server said about every object: its canonical DDL,
  its kind, what it reads, and the order in which a fresh install creates it. It is a
  build artifact: generated, committed, checked in CI, replayed by every install.
- **`check`** is what a pull request runs: the rules, the proof that the base branch plus
  the new migrations gives exactly `schema/`, a fresh install as in production, and the
  tests.
- **`install`** deploys: a fresh database from `schema/`, an existing one by its pending
  migrations, under a lock against concurrent deploys, verified afterwards.

### The server is the oracle

ModHouse does not guess what an object depends on from the text of its SQL. `schema
refresh` builds the schema on a real ClickHouse (a scratch database, dropped afterwards)
and asks the server: the canonical DDL, the tables a view fires on, the dictionaries a
query looks up, the targets of materialized views. What the server confirms goes into
`schema.lock`; what it cannot confirm is marked so, and the checks that need it skip it
with a note instead of guessing.

This is why the order of a fresh install is right: every table, view and dictionary is
created first, the objects that start data flows (Kafka and other streaming consumers,
refreshable views) last, when everything they write into exists, so that on a new
environment connected to live flows no consumer starts before its targets.

### Two paths, one schema

The proof at the heart of ModHouse: the base schema plus the migrations of a branch
(an incremental upgrade, as production gets) must give the same database as a fresh
install of the `schema/` of the branch. Both are built in scratch databases and compared
object by object: the canonical DDL, objects found on one side only, the tables each
view fires on. `schema refresh` proves what it writes; `check` proves it again on the
pull request. A schema file edited by hand fails the proof: changes go through
migrations.

## Modules and layers

A shared ClickHouse often serves several workloads: ingestion, reports, integrations,
each owned by someone. **Modules** give each its own folder of migrations, schema and
tests, with declared dependencies; **layers** give the direction in which data flows.
The example below is [`examples/shop`](https://github.com/gchernikov/modhouse/tree/main/examples/shop).

```text
modules/
  shop/                 the data of the shop
    module.yaml         exposes: [orders, dict_customers]
    schema/kafka/       kafka_orders: the stream (layer source, by its engine)
    schema/raw/         raw_orders: the messages as they came (layer raw)
    schema/core/        orders, customers, dict_customers (layer core)
  reports/              daily revenue, read by the application billing
    module.yaml         depends_on: [shop], prefix: reports__
    schema/mart/        reports__daily_revenue, reports__mv_daily_revenue (layer mart)
```

- **A module** owns the objects of its schema files and of its migrations. It declares
  the modules it reads (`depends_on`) and the objects others may read (`exposes`). A
  module installs after its dependencies, and an environment can install a subset of
  modules.
- **A layer** says where an object stands in the flow of data: `source` → `raw` →
  `staging` → `core` → `mart` in the recommended standard. The layer of each object
  comes from its folder (`schema/core/`) or the prefix of its name (`raw_`), so one
  module holds several layers. An object reads only its own layer and earlier ones (rule `layer_order`).
- **Public** layers (`mart` by default) are what applications read. The checks of the
  data model can hold them to more: a `COMMENT` on every object and column, a contract,
  no column dropped without saying so.

What keeps the boundaries are rules, checked in CI, not grants of ClickHouse:
`no_foreign_writes` (a module changes only its own objects), `module_dependencies` (it
reads only declared modules and their exposed objects, by the dependencies the server
reports), `layer_order` (no read against the flow). See [Rules](spec/RULES.md) and
[Policy](guides/POLICY.md).

## Tests

Tests are files next to the SQL of a module, in `tests/`, run by `modhouse test` and by
`check`:

- **Smoke**: every object of `schema/` exists. Always on.
- **Contracts**: what readers rely on. A contract by object
  (`tests/contracts/<object>.csv`) lists the columns and types an object must keep; a
  contract of a consumer is the queries an application runs (below).
- **Scenarios**: input rows (`given/`, JSONL or CSV) go through the real objects, and
  the result is compared with the expected rows (`expect/`). They test what a
  materialized view computes, not just that it exists.
- **Tests of a migration** (`tests/migrations/<version>/`): a scenario around one
  migration, rows in the schema before it and the expected rows after it, run on the
  upgrade path while the migration is new. It catches a wrong backfill or lost rows.

How to write each: [Testing](guides/TESTING.md); the formats:
[TESTS_FORMAT.md](spec/TESTS_FORMAT.md).

## Contracts of consumers

The strongest contract of an object is the query its reader runs. An application keeps
its queries in its own repository; the ModHouse project brings that folder in (a git
submodule, a copy in CI) as `tests/contracts/<consumer>/`. `modhouse check` compiles each
query against the new schema: a change that breaks a reader fails the pull request of
the schema, not the deploy of the application. The reader states what it needs, the
owner of the schema keeps it working: the dependency points from the schema to its
readers' needs, not the other way. How to set it up: [Contracts](guides/CONTRACTS.md).

## Topologies

`topology.mode` in `modhouse.yaml` says how the database is deployed:

- **`single`** (the default): one server. A deploy is locked by a table of the database.
- **`cluster`**: several servers, schema changes as `ON CLUSTER` statements in the SQL of
  the project (rule `on_cluster` checks them), `Replicated*` engines; the lock lives in
  Keeper; `verify` checks every replica.
- **`replicated`**: a database of engine `Replicated`, whose log applies every DDL on
  every replica; the SQL has no `ON CLUSTER`.

Setting them up: [Configuration](guides/CONFIGURATION.md#topology).
