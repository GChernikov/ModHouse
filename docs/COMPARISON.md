# Comparison

Where ModHouse stands among the tools that manage a ClickHouse schema, and when another
one fits better. The table shows where the tools differ, not everything each of them
does; tools change, so check their own documentation before you decide.

## The approach

Tools for a database schema lean one of two ways, and several combine them:

- **Imperative migrations** (goose, golang-migrate, Flyway): a list of changes applied
  in order. Simple and explicit; the current schema is not what you edit, and a fresh
  install is not, as a rule, compared with an upgraded database.
- **Declarative schema** (Atlas, chkit, housekeeper): you describe the desired schema
  and the tool generates the migration. Convenient for simple changes, but on
  ClickHouse a generated plan does not know the data: a backfill, a recreated table or
  a paused stream are written by hand anyway.

ModHouse keeps people in charge of the changes: you write the migrations, ModHouse
writes the current schema (`schema/`) from them on a real ClickHouse and proves on every
pull request that a fresh install and an upgrade give the same schema.

## By feature

A marked cell links to the notes on its tool, below the table; a `?` links to
[how the table was checked](#how-the-table-was-checked).

<div class="mh-compare" markdown>

| | ModHouse | goose / golang-migrate | Flyway | Atlas (Pro) | chkit | clickhouse-migrations |
|---|---|---|---|---|---|---|
| **Changes** | | | | | | |
| Generates migrations from the schema | [no](#modhouse) | no | no | yes | yes | [yes](#clickhouse-migrations) |
| Current schema kept as files; fresh install from it | yes | no | no | yes | [yes](#chkit) | [partly](#clickhouse-migrations) |
| Checks that a fresh install equals an upgrade | yes | no | no | [partly](#atlas-pro) | [n/a](#chkit) | [partly](#clickhouse-migrations) |
| Rollback (Down) | [yes](#modhouse) | yes | [paid](#flyway) | yes | no | yes |
| Variables per environment in SQL | yes | [partly](#goose-and-golang-migrate) | yes | yes | [in code](#chkit) | yes |
| **Deployment** | | | | | | |
| Takes over an existing database | [yes](#modhouse) | [partly](#goose-and-golang-migrate) | yes | yes | [partly](#chkit) | [partly](#clickhouse-migrations) |
| Records where a failed migration stopped | yes | [partly](#goose-and-golang-migrate) | [partly](#flyway) | [yes](#atlas-pro) | yes | no |
| Lock against concurrent deployments | yes | [no](#goose-and-golang-migrate) | no | [?](#how-the-table-was-checked) | yes | [opt-in](#clickhouse-migrations) |
| Detects drift of a live database | [partly](#modhouse) | no | [paid](#flyway) | yes | yes | yes |
| **ClickHouse** | | | | | | |
| Cluster: `ON CLUSTER`, replicated state | yes | [partly](#goose-and-golang-migrate) | [partly](#flyway) | yes | yes | [partly](#clickhouse-migrations) |
| Install order of streams (Kafka, MVs, dictionaries) | yes | no | no | [partly](#atlas-pro) | [partly](#chkit) | [partly](#clickhouse-migrations) |
| **Quality** | | | | | | |
| Lint rules for ClickHouse | yes | no | no | yes | yes | yes |
| Data tests and contracts | yes | no | no | [?](#how-the-table-was-checked) | no | no |
| Modules: objects owned by a module, declared dependencies | yes | no | no | no | no | no |
| **Operations** | | | | | | |
| Review and approval interface | [no](#modhouse) | no | [?](#how-the-table-was-checked) | yes | [?](#how-the-table-was-checked) | no |
| Runtime | Go binary | Go binary | JVM | Go binary | Node or Bun | Python |
| **Platform** | | | | | | |
| ClickHouse Cloud | [no](#modhouse) | yes | [?](#how-the-table-was-checked) | yes | yes | yes |
| License | Apache-2.0 | MIT | [Apache-2.0](#flyway) | [paid](#atlas-pro) | MIT | MIT |

</div>

## How the table was checked

From the documentation and source code of each tool, studied in November 2026
([research/TOOLS_SURVEY.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/TOOLS_SURVEY.md),
[research/ALTERNATIVES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/ALTERNATIVES.md))
and checked again in December 2026. A `?` is a feature the tool's documentation does not
confirm for ClickHouse: it may exist. Corrections are welcome as issues.

## The tools

### ModHouse

Apache-2.0, a single Go binary, for self-hosted ClickHouse.

- **Generates migrations:** no, by design: people write the migrations, ModHouse writes
  the schema from them.
- **Rollback:** only where the configuration allows it (`allow_rollback`, off by
  default); production goes forward with a new migration.
- **Takes over an existing database:** `adopt` compares every object with
  `schema.lock` and can take over the history of a previous migrator, such as goose
  ([Moving to ModHouse](guides/MIGRATING.md)).
- **Detects drift:** partly. `verify` checks that every object exists where it should
  and `diff` compares two databases; comparing the definitions of a live database with
  the files is planned.
- **Review interface:** none: changes go through pull requests in git.
- **ClickHouse Cloud:** not yet. ModHouse refuses Cloud for now; support may be added
  later.

[↑ Back to the table](#by-feature)

### goose and golang-migrate

[goose](https://github.com/pressly/goose) and
[golang-migrate](https://github.com/golang-migrate/migrate): plain SQL migrators in Go,
MIT. Where they differ, and what is behind their marked cells:

- **Variables:** goose substitutes environment variables (`-- +goose ENVSUB ON`);
  golang-migrate does not.
- **Takes over a database:** the version is set by hand (`force` in golang-migrate).
- **Records a failure:** golang-migrate keeps a `dirty` flag; goose records nothing.
- **Lock:** goose locks on Postgres only; the lock of golang-migrate lives in the
  memory of one process.
- **Cluster:** the version table of goose is a plain `MergeTree`; `x-cluster-name` of
  golang-migrate creates only its version table `ON CLUSTER`, a mode the project calls
  "not officially supported". Neither adds `ON CLUSTER` to your statements.

[↑ Back to the table](#by-feature)

### Flyway

[Flyway](https://github.com/flyway/flyway) by Redgate, on the JVM. ClickHouse support is
a community plugin.

- **Rollback:** undo migrations need a paid edition (Teams).
- **Records a failure:** a failed migration stays marked `success = 0` until `repair`.
- **Detects drift:** `check -drift` is an Enterprise feature.
- **Cluster:** the plugin creates its history table `ON CLUSTER`, one history per shard;
  your statements carry `ON CLUSTER` themselves.
- **License:** Apache-2.0 for the community edition and the plugin.

[↑ Back to the table](#by-feature)

### Atlas (Pro)

[Atlas](https://atlasgo.io/guides/clickhouse) by Ariga, declarative and versioned. Its
ClickHouse support is in the paid Pro plan, so every cell of the column applies to Pro.

- **Checks a fresh install:** Atlas loads the desired schema into a scratch database and
  compares it with the target: a check when a migration is planned, not a proof on every
  change that a fresh install and an upgrade give the same schema.
- **Records a failure:** without a transaction, a new run resumes from the statement
  that failed.
- **Install order:** its own dependency graph, e.g. dictionaries after their sources,
  without the notion of data flows: it does not know that a Kafka stream must start
  last.

[↑ Back to the table](#by-feature)

### chkit

[chkit](https://github.com/obsessiondb/chkit) by ObsessionDB, MIT, TypeScript (a Python
port in beta).

- **Current schema:** a DSL in TypeScript or Python, not SQL files.
- **Checks a fresh install:** not applicable: the migrations are generated from the
  schema.
- **Variables:** the configuration is code, so values are computed there.
- **Takes over a database:** a plugin imports a live database.
- **Install order:** a graph of references, without data flows.

[↑ Back to the table](#by-feature)

### clickhouse-migrations

[clickhouse-migrations](https://github.com/zifter/clickhouse-migrations), Python, MIT:
the closest to ModHouse in spirit.

- **Generates migrations:** `diff` writes a migration for review and never applies it;
  changes that need a rebuilt table are refused.
- **Current schema:** `dump` writes ordered SQL; installing from it and marking the
  migrations applied (`baseline`) are done by hand.
- **Checks a fresh install:** can be assembled in CI: `migrate` into a scratch database,
  then `dump --check`.
- **Takes over a database:** `baseline` marks migrations applied without comparing.
- **Lock:** a KeeperMap lock, turned on with `--lock`.
- **Cluster:** the state table is replicated; your statements carry `ON CLUSTER`
  themselves, and there is no wait for the queue of distributed DDL.
- **Install order:** `dump` orders by references, without data flows.

[↑ Back to the table](#by-feature)

## Other migrators

- [Liquibase](https://github.com/liquibase/liquibase) with a
  [community extension for ClickHouse](https://github.com/MEDIARITHMICS/liquibase-clickhouse),
  inactive since 2023.
- [housekeeper](https://github.com/Noibu/housekeeper): declarative, generated from SQL
  files, GPL-3.0.
- [db-migrator.go](https://github.com/raoptimus/db-migrator.go): Yii-style up and down
  migrations for several databases, with a mode for `Replicated` databases.
- [houseplant](https://github.com/juneHQ/houseplant): migrations in YAML with a section
  per environment.
- [Ptah](https://github.com/stokaro/ptah) and [chschema](https://github.com/PostHog/chschema):
  declarative; Ptah's ClickHouse support is limited, chschema computes a diff but does
  not apply it.

## Other categories

- [dbt](https://github.com/ClickHouse/dbt-clickhouse) and SQLMesh build models defined
  by `SELECT` statements. ModHouse manages the objects around them: streaming engines,
  `ALTER` and backfill migrations of tables that hold data, the order of an install on
  a cluster. The two can be used together.
- [MooseStack](https://github.com/514-labs/moose) is a framework to build an analytical
  application on; ModHouse is a schema tool for an existing ClickHouse.
- [Bytebase](https://www.bytebase.com) is a review and approval platform for many
  databases; for ClickHouse it runs the changes, without managing the schema.

## When another tool fits better

- **One application, one small schema, one server:** a plain migrator such as goose is
  enough; ModHouse pays off when a cluster, streams and materialized views make the order
  and the proof matter, or when several parts of a model share a database.
- **You want migrations generated for you:** a declarative tool (Atlas, chkit) does that;
  ModHouse never will.
- **Your transformations are `SELECT` models built by runs:** dbt is built for them;
  keep the ingestion objects in ModHouse if you need both.
- **ClickHouse Cloud:** ModHouse supports self-hosted ClickHouse only, for now.
- **You need a tool with years of production use behind it:** ModHouse is new. goose,
  Flyway and Atlas have been used in production for years; choose one of them if that
  matters more than what ModHouse adds.
