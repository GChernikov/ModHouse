# Concepts

What ModHouse is made of, why each part exists, and how they work together. The
[Get started](GET_STARTED.md) page shows the commands; this page explains them.

## How it works

ModHouse is a command-line tool. It keeps no server and no database of its own: its
state is a few tables in your ClickHouse database, and everything else is files in git.

<picture>
  <source media="(max-width: 700px)" srcset="images/how-it-works-narrow.svg">
  <img src="images/how-it-works.svg" alt="How ModHouse works: on your machine you write migrations and tests and schema refresh derives schema/ and schema.lock; in the pull request your CI runs modhouse check; after merge, the deployment of each environment runs modhouse install.">
</picture>

Git and your CI carry the change from one stage to the next; ModHouse is the commands
each stage runs, not a service that orchestrates them. No arrow goes from `schema/` to a
migration: ModHouse never writes migrations.

- **Migrations** are versioned SQL files you write to update existing databases.
  Each file has its own version and can contain multiple SQL statements and an optional
  `Down` section.
- **`schema/`** is the schema as it is now, one file per object. You read it to know what
  a table looks like today, without replaying dozens of migrations; a fresh database is
  installed from it. `schema refresh` writes it.
- **`schema.lock`** records what the server said about every object: its canonical DDL,
  its kind, what it reads, and the order in which a fresh install creates it. It is a
  build artifact: generated, committed, checked in CI, replayed by every install.
- **`check`** is what a pull request runs: the rules, the proof that the base branch plus
  the new migrations gives a schema equivalent to `schema/`, a fresh install as in
  production, and the tests.
- **`install`** deploys: a fresh database from `schema/` (the migrations are recorded as
  applied, not run), an existing one by its pending migrations, under a lock against
  concurrent deployments, verified afterwards. It runs neither the rules nor the tests:
  those belong to the pull request.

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
(an incremental upgrade, as production gets) must give a schema equivalent to a fresh
install of the `schema/` of the branch. Both are built in scratch databases on the
ClickHouse you configure, with its release, topology and values of the variables, and
compared object by object: the canonical DDL, objects found on one side only, the
tables each view fires on. `schema refresh` proves what it writes; `check` proves it
again on the pull request. A value the server hides is left out of the comparison: a
password, and from ClickHouse 26.11 the arguments of the calls of parameterised views
(`check` lists the objects compared so). `schema refresh` still writes those values
from the migrations, never the server's `'[HIDDEN]'`.

This is the equivalence of schemas, not of data: the scratch databases hold no data,
so the proof says nothing about the rows a backfill writes, the offsets of a stream or
the contents of production. Tests check the data you give them
([Testing](guides/TESTING.md)). Nor does it watch production: a change made there by
hand is found by `verify` (an object missing on a replica) or `diff` (two databases
compared), when you run them.

## Modules and layers

A shared ClickHouse often serves several workloads: ingestion, reports, integrations,
each owned by someone. **Modules** give each its own folder of migrations, schema and
tests, with declared dependencies; **layers** give the direction in which data flows.
The example below is [`examples/shop`](https://github.com/gchernikov/modhouse/tree/main/examples/shop).

```text
modules/
  shop/                 the data of the shop
    module.yaml         exposes: [orders, dict_customers]
    schema/kafka/       kafka_order_v1_event: the stream (layer source, by its engine)
    schema/raw/         raw_order_v1_event: the messages as they came (layer raw)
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

ModHouse checks these boundaries in CI; they are not ClickHouse access permissions. On by
default: `no_foreign_writes` (a module changes only its own objects) and
`module_dependencies` (it reads only declared modules and their exposed objects, by the
dependencies the server reports). Off by default, so that taking over an existing
schema is not noisy, and turned on in `rules:` of `modhouse.yaml`: the checks of the
data model, such as `layer_order` (no read against the flow) and the checks of public
objects, as [`examples/starter`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/modhouse.yaml)
does. See [Rules](spec/RULES.md) and [Policy](guides/POLICY.md).

## Tests

Keep your test files alongside the module’s SQL in `tests/`. `modhouse test` runs
smoke checks, contracts, and scenarios against an installed schema. `modhouse check`
includes those checks and runs migration tests as part of its consistency step.

- **Smoke**: every object of `schema/` exists. Always on.
- **Contracts**: what readers rely on. A contract by object
  (`tests/contracts/<object>.csv`) lists the columns and types an object must keep.
  A [consumer contract](#consumer-contracts) checks the queries an application runs.
- **Scenarios**: input rows (`given/`, JSONL or CSV) go through the real objects, and
  the result is compared with the expected rows (`expect/`). They test what a
  materialized view computes, not just that it exists.
- **Migration tests** (`tests/migrations/<version>/`) load data before a migration and
  check the results after it. `check consistency` runs them for new migrations that run
  on the upgrade path.

How to write each: [Testing](guides/TESTING.md); the formats:
[TESTS_FORMAT.md](spec/TESTS_FORMAT.md).

## What checks what

Each mechanism answers one question; none of them alone is a guarantee that a change is
correct.

| Mechanism | What it checks | Where it runs | What it stops |
|---|---|---|---|
| Project errors | what ModHouse cannot work with: names of files, versions, variables, the graph of modules | `lint`, `check`, and before `plan`, `install`, `adopt`, `reapply` change anything | every command; no setting turns them off |
| Rules | conventions of migrations, modules and the data model, at a level you configure | `lint`, `check` | the pull request, at level `error` |
| Consistency | base + new migrations give a schema equivalent to `schema/`; the tests of the new migrations | `schema refresh`, `check consistency`, `check` | the refresh, the pull request |
| Tests | smoke, contracts, scenarios, the dependencies between modules | `test`, `check` | the pull request |
| Preflight | the environment: topology, grants, macros, objects of other databases | `install`, when it has something to apply | the deployment, before any change |
| Verify | every object of `schema/` is there, on every replica | `verify`, the end of `install` | nothing: it reports (exit 2), the changes stay |

<a id="contracts-of-consumers"></a>

## Consumer contracts

A contract by object is what the owner of the schema thinks readers use; the query a
reader runs is what it actually uses. An application keeps its queries in its own
repository; the ModHouse project brings that folder in (a git submodule, a copy in CI)
as `tests/contracts/<consumer>/`. `modhouse check` compiles each query against the new
schema and, where the reader lists them, checks the types of the columns it reads: a
change that breaks a reader fails the pull request of the schema, not the deployment of
the application. It checks that the queries compile and keep their types, with the
parameter values given or defaulted; not their results, their speed, or the grants of
the application. The reader states what it needs, the
owner of the schema keeps it working: the dependency points from the schema to its
readers' needs, not the other way. How to set it up: [Contracts](guides/CONTRACTS.md).

## Topologies

`topology.mode` in `modhouse.yaml` says how the database is deployed:

- **`single`** (the default): one server. A deployment is locked by a table of the database.
- **`cluster`**: several servers, schema changes as `ON CLUSTER` statements in the SQL of
  the project (rule `on_cluster` checks them), `Replicated*` engines; the lock lives in
  Keeper; `verify` checks every replica.
- **`replicated`**: a database of engine `Replicated`, whose log applies every DDL on
  every replica; the SQL has no `ON CLUSTER`.

Setting them up: [Configuration](guides/CONFIGURATION.md#topology).
