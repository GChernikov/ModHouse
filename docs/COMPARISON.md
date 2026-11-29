# Comparison

Where ModHouse stands among the tools that manage a ClickHouse schema, and when another
one fits better. The facts about the other tools come from the survey of November 2026
([research/ALTERNATIVES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/ALTERNATIVES.md),
[research/TOOLS_SURVEY.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/TOOLS_SURVEY.md)); tools change, so check their own
documentation before you decide.

## The approach

Tools for a database schema lean one of two ways, and several combine them:

- **Imperative migrations** (goose, golang-migrate, Flyway, Liquibase): a list of changes
  applied in order. Simple and explicit; the current schema is not what you edit, and a
  fresh install is not, as a rule, compared with an upgraded database.
- **Declarative schema** (Atlas, housekeeper, chkit, chschema): you describe the desired
  schema and the tool generates the migration; some also keep versioned migrations.
  Convenient for simple changes, but on ClickHouse a generated plan does not know the
  data: a backfill, a recreated table or a paused stream are written by hand anyway.

ModHouse combines them its own way and keeps people in charge of the changes: you write
the migrations,
ModHouse writes the desired state (`schema/`) from them on a real ClickHouse and proves
on every pull request that both give an equivalent schema. Around that it adds what a
shared ClickHouse needs: modules with owners and declared dependencies, the rules of a
data model, tests next to the SQL, and a deployment that knows the cluster and orders flows.

## By tool

| Tool | Model | ClickHouse | Where ModHouse differs |
|---|---|---|---|
| [goose](https://github.com/pressly/goose), [golang-migrate](https://github.com/golang-migrate/migrate) | imperative up/down migrations | a dialect or driver; the version table is not cluster-aware | `schema/` proven against the migrations, modules, cluster handling, tests; ModHouse supports Goose SQL migration files |
| [Flyway](https://github.com/flyway/flyway), [Liquibase](https://github.com/liquibase/liquibase) | imperative, on the JVM | community or limited support | no JVM; ClickHouse objects (streams, materialized views, dictionaries) handled as such; data tests |
| [clickhouse-migrations](https://github.com/zifter/clickhouse-migrations), [houseplant](https://github.com/juneHQ/houseplant) | imperative SQL migrations | native | the desired state, modules, tests, rules |
| [Atlas](https://atlasgo.io/guides/clickhouse) | declarative and versioned, generated migrations, lint, drift | in the paid plan | open source for ClickHouse; migrations written by people and proven; ownership by modules, not by authors |
| [housekeeper](https://github.com/Noibu/housekeeper) | declarative, generated from SQL files | native; `ON CLUSTER` only in dumps | migrations by hand (backfills included), modules, variables, Down, a lock, data tests |
| [chkit](https://chkit.obsessiondb.com) | schema in a TypeScript or Python DSL, generated and hand-written migrations | native, cluster-aware | SQL files instead of a DSL, no Node in the deploy; modules, variables, Down, data tests |
| [chschema](https://github.com/PostHog/chschema) | declarative HCL per environment | native | migrations by hand, ownership by modules, data tests |
| dbt ([dbt-clickhouse](https://github.com/ClickHouse/dbt-clickhouse)) | models defined by `SELECT` statements, built by runs | an adapter | the changes around the models: streaming engines, `ALTER` and backfill migrations of tables that hold data, the order of an install on a cluster, written as SQL migrations; the two can be used together |
| [MooseStack](https://github.com/514-labs/moose) | an application framework (OLAP, streaming, workflows) | native | a schema tool for an existing ClickHouse, not a framework to build on |

## When another tool fits better

- **One application, one small schema, one server:** a plain migrator such as goose is
  enough; ModHouse pays off when several workloads or teams share a database, or when a
  cluster, streams and materialized views make the order and the proof matter.
- **You want migrations generated for you:** a declarative tool (Atlas, chkit) does that;
  ModHouse never will.
- **Your transformations are `SELECT` models built by runs:** dbt is built for them;
  keep the ingestion objects in ModHouse if you need both.
- **ClickHouse Cloud:** ModHouse supports self-hosted ClickHouse only, for now.
