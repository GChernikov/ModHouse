# Comparison

ModHouse is a SQL-first migration tool for self-hosted ClickHouse. It combines
hand-written migrations with a generated, deployable schema, preserving supported
variable placeholders and checking both deployment paths on real ClickHouse.

## The approach

| Approach | What engineers maintain | What the tool does |
|---|---|---|
| Migration-first (goose, golang-migrate, Flyway) | SQL migrations | Applies pending changes in order. Flyway also supports baseline migrations. |
| Schema-first (Atlas, chkit, housekeeper) | Desired schema | Plans changes from the desired state; Atlas also supports direct declarative deployment. |
| Both workflows (clickhouse-migrations) | SQL migrations or desired SQL schema | Applies hand-written SQL or generates migration SQL from the desired state. |
| ModHouse | SQL migrations | Derives the current SQL schema, verifies it and deploys either the schema or pending migrations. |

Schema-first does not mean hand-written migrations are unavailable. Atlas and chkit
allow custom SQL migrations alongside generated ones. Atlas also supports inspecting
a migration directory and exporting its schema. ModHouse makes hand-written SQL
migrations the input to its schema generation and validation workflow; it never
plans migration SQL from a desired schema.

## Key differences

### Current schema derived from migrations

`modhouse schema refresh` applies the new migrations to the base schema on a disposable
ClickHouse server and generates one SQL file per object in `schema/` plus `schema.lock`.
Review the migration and resulting schema together in Git. New environments install
the current schema directly; existing ones receive pending migrations. No separate
baseline script needs to be maintained.

### Variable placeholders survive schema generation

Substitution at execution time is not the same as preserving placeholders in the
generated schema. A dictionary source, for example, can retain:

```sql
FROM `${CH_DB}`.customers FINAL
```

ModHouse keeps unchanged definitions verbatim and preserves supported placeholders
when regenerating changed objects. The same schema files work with different
environment values. Unsupported or ambiguous placements fail refresh rather than
silently producing an incorrect template. See [configuration](guides/CONFIGURATION.md#values-from-the-environment)
and [placeholder limitations](spec/SCHEMA_REFRESH.md#files-from-the-history).

### Portable export from a live database

The migration history is not required to copy an existing schema.
`modhouse schema dump --module shop --portable` exports SQL and the installation
lock, parameterizes supported addresses, credentials and URLs, and reports the
values and infrastructure the target environment needs. Review the dump, supply
the target configuration and use `install` to create a new database's objects.
The source can remain managed by another migrator. See
[Portable schema export](guides/PORTABLE_SCHEMA.md) for the workflow and its limits.
To create only the schema and leave migrations to another tool, use `schema install` or
`schema render` ([Use with an external migrator](guides/EXTERNAL_MIGRATOR.md)).

### Fresh install and upgrade are checked against each other

On real ClickHouse, ModHouse compares two scratch installations. The diagram shows
schema generation and its equivalence check at a high level:

<picture>
  <source media="(max-width: 700px)" srcset="assets/diagrams/schema-consistency-narrow.svg">
  <img src="assets/diagrams/schema-consistency.svg" alt="Two paths to one schema: apply new migrations to the base schema in scratch database A, derive schema/ and schema.lock, install the generated schema in scratch database B, and compare the objects.">
</picture>

`schema refresh` verifies this equivalence before writing files; `modhouse check`
repeats the comparison using the current project files and runs any migration tests.
It does not regenerate the schema. The comparison is about schema, not equality of
historical data. See [How schema refresh works](spec/SCHEMA_REFRESH.md) for the full
algorithm and [Concepts](CONCEPTS.md#two-paths-one-schema) for the limits of the proof.

### ClickHouse-aware deployment

ModHouse checks dependencies against server metadata and query logs, probes materialized
view data flows, and records installation order in `schema.lock`. Creating downstream
objects before activating streams reduces the risk of missed messages. Refreshable
materialized views start after their required objects are ready. Deployment locks and
replica-placement checks cover single-server and clustered environments.

### Data model quality

Add fixture-based transformation and migration tests, consumer query contracts,
module ownership and layer rules as needed. These capabilities are part of the same
Apache-2.0 CLI, not a separate service. See [testing](guides/TESTING.md),
[consumer contracts](guides/CONTRACTS.md) and [rules](spec/RULES.md).

## Compared with clickhouse-migrations

[zifter/clickhouse-migrations](https://github.com/zifter/clickhouse-migrations) is a
close alternative if you already write SQL migrations. It offers environment variable
substitution, dependency-ordered schema dumps, drift detection, migration generation
and an opt-in lock.

| Workflow | clickhouse-migrations | ModHouse |
|---|---|---|
| Current schema | Dump a live database with `dump` | Derive per-object SQL with `schema refresh`, or export a live schema with `schema dump` |
| Environment values | `migrate` and `down` substitute variables; `dump` does not reconstruct placeholders | Supported placeholders survive refresh; `schema dump --portable` parameterizes supported values in a live schema |
| Fresh installation | Apply dumped SQL and record a baseline separately | `install` deploys schema and records migration history |
| Validation | `dump --check` compares the live dump with a file | `check` compares fresh and upgraded schemas and runs tests |

The difference is a maintained, parameterized schema that is verified as part of
every schema change, rather than a separate dump-and-baseline workflow.
See the upstream [dump](https://github.com/zifter/clickhouse-migrations#dumping-the-schema)
and [variable substitution](https://github.com/zifter/clickhouse-migrations#variable-substitution)
documentation. A dump may contain masked passwords and need editing before replay.

## By feature

This table compares documented ClickHouse workflows, not all features available for
other databases. The workflow row describes the documented approach, while capability
rows describe what the tool can do. `no` means not part of the reviewed workflow;
custom CI may provide it. `?` means unconfirmed for ClickHouse. `n/a` means the
criterion does not apply.

<div class="mh-compare" markdown>

| | ModHouse | goose / golang-migrate | Flyway | Atlas (Pro) | chkit | clickhouse-migrations |
|---|---|---|---|---|---|---|
| **Schema and migrations** | | | | | | |
| Primary workflow | Migration-first | Migration-first | Migration-first | Schema-first | Schema-first | Both |
| Hand-written SQL migrations supported | yes | yes | yes | [yes](#atlas-pro) | [yes](#chkit) | yes |
| Generates migration SQL from desired schema | no | no | no | yes | yes | yes |
| Derives SQL schema directly from migration history | yes | no | no | [inspect (general)](#atlas-pro) | no | no |
| Maintains a generated, deployable schema as part of every migration change | yes | no | no | [separate export (general)](#atlas-pro) | no | [separate live dump](#clickhouse-migrations) |
| Fresh install without full history replay | yes | no | [baseline](#flyway) | [checkpoints (general)](#atlas-pro) | [?](#chkit) | [separate steps](#clickhouse-migrations) |
| Variables in SQL migrations | yes | [partly](#goose-and-golang-migrate) | yes | [templates](#atlas-pro) | [in schema code](#chkit) | yes |
| Preserves supported placeholders in generated SQL schema | [yes](#modhouse) | n/a | n/a | [?](#atlas-pro) | n/a | [no](#clickhouse-migrations) |
| Built-in fresh install vs. upgrade schema equivalence check | yes | no | no | [?](#atlas-pro) | [?](#chkit) | [custom CI](#clickhouse-migrations) |
| Dedicated rollback command | [yes](#modhouse) | yes | [Teams+](#flyway) | [yes](#atlas-pro) | no | yes |
| **Deployment** | | | | | | |
| Adoption of existing database | [yes](#modhouse) | [partly](#goose-and-golang-migrate) | yes | yes | [partly](#chkit) | [baseline](#clickhouse-migrations) |
| Records where a failed migration stopped | yes | [partly](#goose-and-golang-migrate) | [partly](#flyway) | yes | yes | no |
| Concurrent deployment lock | yes | [no](#goose-and-golang-migrate) | [no](#flyway) | ? | yes | opt-in |
| Live schema drift detection | [partly](#modhouse) | no | [no](#flyway) | yes | yes | yes |
| **ClickHouse** | | | | | | |
| Cluster: ON CLUSTER, replicated state | yes | [partly](#goose-and-golang-migrate) | [partly](#flyway) | yes | yes | [partly](#clickhouse-migrations) |
| Dependency-aware schema installation | yes | no | no | yes | yes | [dump](#clickhouse-migrations) |
| Delays stream activation until targets exist | yes | no | no | ? | ? | ? |
| **Quality** | | | | | | |
| ClickHouse-specific lint rules | yes | no | no | yes | yes | yes |
| Fixture-based data and migration tests | yes | no | no | [yes](#atlas-pro) | no | no |
| Consumer query and schema contracts | yes | no | no | ? | no | no |
| Module ownership and dependency rules | yes | no | no | no | no | no |
| **Platform** | | | | | | |
| Runtime | Go binary | Go binary | JVM | Go binary | Node / Bun; Python alpha | Python |
| ClickHouse Cloud | no | yes | ? | yes | yes | yes |
| License / access | Apache-2.0 | MIT | [Community / paid](#flyway) | [Pro required](#atlas-pro) | MIT | MIT |

</div>

## How the table was checked

The operational details are based on the November 2026
[tools survey](https://github.com/gchernikov/modhouse/blob/main/docs/research/TOOLS_SURVEY.md)
and [alternatives research](https://github.com/gchernikov/modhouse/blob/main/docs/research/ALTERNATIVES.md).
Key workflow, schema, baseline and testing claims were rechecked against upstream
documentation on 4 December 2026. These are documentation-based comparisons, not
independent execution tests. Atlas features marked `(general)` are documented at
the product level; the specific ClickHouse workflow was not independently confirmed.
Unconfirmed capabilities are marked rather than inferred from support for other
databases. Corrections are welcome as issues.

## The tools

### ModHouse

- No migration generation by design. Placeholder preservation has
  [documented limitations](spec/SCHEMA_REFRESH.md#files-from-the-history).
- Rollback requires `allow_rollback` (off by default).
- `adopt` compares objects against `schema.lock` before taking over migration history.
- `verify` checks existence and replica placement; `diff` compares two databases.
  Full live-definition-to-files drift detection is planned.
- No approval UI, public Go API or ClickHouse Cloud support; still under development.

### goose and golang-migrate

[goose](https://github.com/pressly/goose) and
[golang-migrate](https://github.com/golang-migrate/migrate) are lightweight Go
migrators. goose supports opt-in environment substitution, golang-migrate does not.
golang-migrate records a dirty flag after failure and can force the recorded version.
See the [goose release notes](https://github.com/pressly/goose/releases) for current
SQL substitution support and the [golang-migrate ClickHouse driver](https://github.com/golang-migrate/migrate/tree/master/database/clickhouse)
for cluster limitations. Neither offers a distributed ClickHouse deployment lock in
the reviewed drivers.
goose uses a plain MergeTree history table; golang-migrate supports an optional cluster
name for its history table, but describes this mode as not officially supported.
SQL statements must carry their own ON CLUSTER clauses.

### Flyway

[Flyway](https://github.com/flyway/flyway) uses a community ClickHouse plugin.
Its [baseline migrations](https://documentation.red-gate.com/flyway/flyway-concepts/migrations/baseline-migrations)
skip earlier migrations on new installations. They are separately maintained scripts;
automatic generation and drift detection are advanced capabilities for other supported
databases, not ClickHouse, according to the
[feature summary](https://documentation.red-gate.com/flyway/learn-more-about-flyway/feature-summary)
and [database matrix](https://documentation.red-gate.com/flyway/getting-started-with-flyway/system-requirements/supported-databases-and-versions).
Undo requires Teams or higher. Flyway records failed migrations; ClickHouse repair
has a [reported plugin limitation](https://github.com/flyway/flyway-community-db-support/issues/121).
The plugin creates its history table ON CLUSTER; migration SQL supplies its own
cluster clauses. See the [ClickHouse driver reference](https://documentation.red-gate.com/flyway/reference/database-driver-reference/clickhouse-database).
Community and the ClickHouse plugin are Apache-2.0; commercial editions add features.

### Atlas (Pro)

[Atlas](https://atlasgo.io/guides/clickhouse) documents a schema-first workflow for
ClickHouse: declare the desired state in HCL or SQL, then generate a migration for
review (`migrate diff`) or apply a declarative plan (`schema apply`). It also accepts
[manual migrations](https://atlasgo.io/versioned/new). ClickHouse requires
[Pro or a trial](https://atlasgo.io/features).

Atlas documents [SQL export from a migration directory](https://atlasgo.io/faq/migration-to-sql)
using `schema inspect`, including [splitting exported schema into multiple files](https://atlasgo.io/inspect/database-to-code),
and [cumulative checkpoints](https://atlasgo.io/versioned/checkpoint) that skip
earlier migrations on new installations. These general capabilities are
relevant alternatives; their specific ClickHouse workflows were not confirmed in this
review. Export and checkpoint generation are explicit operations; a mandatory
per-change schema refresh and equivalence check were not confirmed. Atlas supports [template directories](https://atlasgo.io/guides/migration-dirs/template-directory)
for environment-specific SQL. Reconstructing the original placeholders in exported
SQL and automatically comparing fresh and upgraded schemas were not confirmed.

Atlas documents SQL-based [migration tests](https://atlasgo.io/testing/migrate) and
schema tests, with ClickHouse examples in its [GitHub Actions integration](https://atlasgo.io/integrations/github-actions).
It also documents [generated down migrations for ClickHouse](https://atlasgo.io/versioned/down),
which differ from ModHouse's hand-written Down sections. Its dev database normalizes
desired schema before comparison. Atlas supports dependency ordering, additional
objects such as users and grants, and ClickHouse Cloud; delaying streaming consumers
until their downstream targets are ready was not confirmed.

### chkit

[chkit](https://github.com/obsessiondb/chkit) uses TypeScript and
[Python (beta)](https://chkit.obsessiondb.com/getting-started/) definitions.
Its [migration workflow](https://chkit.obsessiondb.com/guides/migration-workflow/)
generates SQL by comparing schema code with a committed JSON snapshot, then deploys
the committed migrations. Hand-written SQL is supported for custom changes, including
[data-preserving structural migrations](https://chkit.obsessiondb.com/guides/data-preserving-migrations/).
Configuration values are computed in schema code; that is not equivalent to preserving
SQL placeholders during schema export. Reverting a change can be expressed as a new
forward migration; no dedicated rollback command was found in the reviewed CLI. A plugin imports existing databases,
and drift detection compares live schema with definitions. No built-in fresh-install
shortcut or proof comparing a fresh installation to an upgrade was confirmed.

### clickhouse-migrations

See [the workflow comparison above](#compared-with-clickhouse-migrations). The
tool also supports Down migrations, baseline adoption without comparing definitions,
an opt-in KeeperMap lock and replicated migration state. Its `diff` command creates a
scratch ClickHouse database from a target SQL schema and compares it with the live
database before generating migration SQL. This is a schema-first alternative to its
manual migration workflow. The earlier survey did not find a wait for the distributed
DDL queue.

## Other tools

- [Liquibase](https://github.com/liquibase/liquibase) has a
  [community ClickHouse extension](https://github.com/MEDIARITHMICS/liquibase-clickhouse).
- [housekeeper](https://github.com/Noibu/housekeeper) generates changes from SQL definitions.
- [db-migrator.go](https://github.com/raoptimus/db-migrator.go) supports Yii-style migrations
  and Replicated databases.
- [houseplant](https://github.com/juneHQ/houseplant) uses YAML migrations.
- [Ptah](https://github.com/stokaro/ptah) and [chschema](https://github.com/PostHog/chschema)
  offer declarative schema tooling.
- [dbt](https://github.com/ClickHouse/dbt-clickhouse) and SQLMesh build query-based models;
  they can complement ModHouse for ingestion objects and stateful schema migrations.
- [MooseStack](https://github.com/514-labs/moose) is an analytical application framework;
  [Bytebase](https://www.bytebase.com) focuses on database change review and approval.

## When another tool fits better

- A small schema with a short migration history: a plain migrator may suffice.
- Automatic migration generation: consider Atlas or chkit.
- ClickHouse Cloud: ModHouse does not support it yet.
- SQL models rebuilt by scheduled runs: consider dbt or SQLMesh.
- Established production track record or approval UI: ModHouse is new and has no
  dedicated review interface.

If your team writes SQL migrations and wants an up-to-date, parameterized schema
with verified deployment paths, start with [Get started](GET_STARTED.md) or
[switch from another migrator](guides/MIGRATING.md#from-another-migration-tool).
