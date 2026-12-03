# Comparison

Where ModHouse stands among the tools that manage a ClickHouse schema, and when another
one fits better. The table shows where the tools differ, not everything each of them
does; tools change, so check their own documentation before you decide.

## The approach

ModHouse combines hand-written SQL migrations with a generated, deployable schema.
Engineers decide how data and schema change; ModHouse derives the current schema from
those changes on real ClickHouse. It never generates migrations.

Other tools cover different parts of this workflow:

- **Migration-first tools** (goose, golang-migrate) execute explicit changes in order.
  Flyway also supports cumulative [baseline migrations](https://documentation.red-gate.com/fd/baseline-migrations-273973336.html)
  for new environments.
- **Schema-first tools** (Atlas, chkit, housekeeper) generate SQL changes from a desired
  schema. This is useful when the team wants migration generation; some changes still
  need explicit data migrations or a carefully reviewed cutover.
- **Tools that combine approaches** include clickhouse-migrations, which supports
  hand-written migrations, schema dumps and optional migration generation, and Atlas,
  which also supports a versioned migration workflow.

The distinction is not that other tools cannot produce schema files or skip old
migrations. It is how ModHouse keeps the current SQL schema, its migration history
and its deployment checks connected in one workflow.

## What ModHouse adds

### A current schema, derived from migrations

After a migration, `modhouse schema refresh` applies the new changes to the base
schema on a disposable ClickHouse server. It produces `schema/` (one SQL file per
object) and `schema.lock` (canonical DDL, dependency information and installation
order). The team reviews the migration and the resulting schema together in Git.

Unlike a periodically maintained baseline or a separate live schema dump, the current
schema is a regular output of each change. `modhouse install` uses it to create new
environments without replaying the historical migrations; existing environments
receive their pending migrations. See [schema refresh](spec/SCHEMA_REFRESH.md).

### Environment placeholders survive schema generation

Substituting values when running SQL is not the same as preserving the placeholders
when deriving the current schema. For example, a dictionary may refer to a source
database whose name differs between development and production:

```sql
FROM `${CH_DB}`.customers FINAL
```

ModHouse preserves supported placeholders in generated schema files, including
dictionary source queries, so the same files can be deployed with different values.
Where a changed object's DDL is reconstructed from the server, supported placeholders
are recovered by statement position, not by guessing from substituted values.
Unchanged definitions are kept verbatim. `dump.database_var` handles the database
name in supported contexts, including dictionary queries in scratch databases.
Unsupported or ambiguous placements can make refresh fail rather than produce an
incorrect template. See [configuration](guides/CONFIGURATION.md#values-from-the-environment)
and [placeholder limitations](spec/SCHEMA_REFRESH.md#files-from-the-history).

### Two deployment paths, checked against each other

ModHouse installs the base schema and applies the branch migrations in one scratch
database, then installs the resulting schema in another and compares them.
`schema refresh` refuses to write an unproven schema; `modhouse check` independently
checks that the committed target schema matches the upgrade path, including any
migration tests. This detects a divergence before deployment, not just a difference
between a live database and a schema file. The proof concerns schema equivalence,
not equality of historical data in a fresh and an upgraded environment.

### ClickHouse-aware installation and model checks

ModHouse checks object dependencies against server metadata and query logs, and
probes materialized view data flows during schema generation. Fresh installs create
the required objects before activating streaming consumers and refreshable
materialized views, reducing the risk of messages being missed when targets are absent.

Teams can also add fixture-based transformation and migration tests, consumer SQL
contracts, and rules for module ownership, allowed dependencies and data model layers.
These checks run on real ClickHouse where a server is needed; they complement SQL
linting and migration history checks. See [testing](guides/TESTING.md),
[consumer contracts](guides/CONTRACTS.md) and [rules](spec/RULES.md).

All of these capabilities are available in the Apache-2.0 CLI, without a separate
service. ModHouse is still under development and supports self-hosted ClickHouse only.

## By feature

The comparison concerns documented ClickHouse workflows, not every capability a tool
has for other databases. A linked cell explains a qualification; `?` means support
for the particular ClickHouse workflow was not confirmed. `no` means the feature
is not part of the documented workflow, not that it cannot be built with custom CI.

<div class="mh-compare" markdown>

| | ModHouse | goose / golang-migrate | Flyway | Atlas (Pro) | chkit | clickhouse-migrations |
|---|---|---|---|---|---|---|
| **Changes** | | | | | | |
| Generates migrations from the schema | [no](#modhouse) | no | no | yes | yes | [yes](#clickhouse-migrations) |
| Current schema kept as files; fresh install from it | yes | no | [baseline](#flyway) | yes | [DSL](#chkit) | [dump](#clickhouse-migrations) |
| Current SQL schema derived from hand-written migrations | yes | no | [baseline](#flyway) | [checkpoint](#atlas-pro) | no | [dump](#clickhouse-migrations) |
| Checks that a fresh install equals an upgrade | yes | no | no | [?](#atlas-pro) | [?](#chkit) | [custom CI](#clickhouse-migrations) |
| Rollback (Down) | [yes](#modhouse) | yes | [paid](#flyway) | yes | no | yes |
| Variables per environment in SQL | yes | [partly](#goose-and-golang-migrate) | yes | yes | [in code](#chkit) | yes |
| Preserves SQL placeholders when deriving schema from migrations | [yes](#modhouse) | n/a | [?](#flyway) | [?](#atlas-pro) | n/a | [no](#clickhouse-migrations) |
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
| Fixture-based data and migration tests | yes | no | no | [?](#atlas-pro) | no | no |
| Consumer query and schema contracts | yes | no | no | [?](#atlas-pro) | no | no |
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
with the key schema, baseline, variable and testing claims rechecked on 3 December 2026
against the upstream documentation linked below. The remaining operational rows retain
findings from the earlier survey. A `?` marks unconfirmed ClickHouse support;
it may exist. Corrections are welcome as issues.

## The tools

### ModHouse

Apache-2.0, a single Go binary, for self-hosted ClickHouse.

- **Generates migrations:** no, by design: people write the migrations, ModHouse writes
  the schema from them.
- **Preserves placeholders:** supported forms survive `schema refresh`, with documented
  [limitations](spec/SCHEMA_REFRESH.md#files-from-the-history); this is distinct from
  substituting variables at execution time.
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

- **Baseline migrations:** Flyway can skip old versioned migrations using a cumulative
  [baseline migration](https://documentation.red-gate.com/fd/baseline-migrations-273973336.html).
  This is a separate snapshot, not the automatically refreshed per-object schema and
  two-path proof of ModHouse. Flyway's documented
  [automatic migration generation](https://documentation.red-gate.com/flyway/database-development-using-flyway/generating-migrations)
  does not list ClickHouse among its supported databases.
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

- **Checkpoints:** Atlas documents [`migrate checkpoint`](https://atlasgo.io/versioned/checkpoint),
  which replays migrations on a dev database and generates a cumulative SQL checkpoint.
  Its availability and placeholder preservation for ClickHouse were not confirmed.
- **Schema validation:** Atlas uses a dev database to normalize the desired schema and
  plan changes. The reviewed ClickHouse documentation does not establish the same
  built-in base-plus-branch-migrations versus committed-schema proof as ModHouse.
- **Testing:** Atlas documents [migration tests](https://atlasgo.io/testing/migrate)
  and [schema tests](https://atlasgo.io/testing/schema) with SQL and HCL. Support for
  these specific ClickHouse workflows was not confirmed; do not read `?` as absence
  of an Atlas testing framework.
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
- **Checks:** its [migration workflow](https://chkit.obsessiondb.com/guides/migration-workflow/)
  generates migrations from definitions and checks pending migrations, checksums and
  live drift. A built-in proof of the two deployment paths was not confirmed.
- **Variables:** the configuration is code, so values are computed there.
- **Takes over a database:** a plugin imports a live database.
- **Install order:** a graph of references, without data flows.

[↑ Back to the table](#by-feature)

### clickhouse-migrations

[clickhouse-migrations](https://github.com/zifter/clickhouse-migrations), Python, MIT:
the closest to ModHouse in spirit.

- **Generates migrations:** `diff` writes a migration for review and never applies it;
  changes that need a rebuilt table are refused.
- **Current schema:** [`dump`](https://github.com/zifter/clickhouse-migrations#dumping-the-schema)
  writes dependency-ordered SQL from a live database. Applying it and recording the
  migration baseline require a separate workflow.
- **Variables:** [`--var` and `--substitute-env`](https://github.com/zifter/clickhouse-migrations#variable-substitution)
  substitute placeholders in `migrate` and `down`. The upstream documentation explicitly
  says `dump` does not read variables, so it does not reconstruct the original template;
  passwords can appear as `[HIDDEN]`, requiring edits before replay.
- **Checks:** `dump --check` compares a normalized live dump with a file. Teams can
  build additional CI checks around it, but the documented command is not the same
  as installing both deployment paths and comparing them.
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

- **A small schema with a short migration history:** a plain migrator such as goose may
  be enough. ModHouse is useful even on one server when migrations accumulate, new
  environments are created regularly, or schema changes need stronger validation.
- **You want migrations generated for you:** a declarative tool (Atlas, chkit) does that;
  ModHouse never will.
- **Your transformations are `SELECT` models built by runs:** dbt is built for them;
  keep the ingestion objects in ModHouse if you need both.
- **ClickHouse Cloud:** ModHouse supports self-hosted ClickHouse only, for now.
- **You need a tool with years of production use behind it:** ModHouse is new. goose,
  Flyway and Atlas have been used in production for years; choose one of them if that
  matters more than what ModHouse adds.
