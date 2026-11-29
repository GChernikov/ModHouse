# Comparison

Where ModHouse stands among the tools that manage a ClickHouse schema, and when another
one fits better. The facts about the other tools come from the survey of November 2026
([research/ALTERNATIVES.md](research/ALTERNATIVES.md),
[research/TOOLS_SURVEY.md](research/TOOLS_SURVEY.md)); tools change, so check their own
documentation before you decide.

## The approach

Tools for a database schema take one of two ways:

- **Imperative migrations** (goose, golang-migrate, Flyway, Liquibase): a list of changes
  applied in order. Simple and explicit, but the current schema is readable nowhere, and
  nothing proves that a fresh install equals an upgraded database.
- **Declarative schema** (Atlas, housekeeper, chkit, chschema): you describe the desired
  schema and the tool generates the migration. Convenient for simple changes, but on
  ClickHouse the generated plan does not know the data: a backfill, a recreated table or
  a paused stream are written by hand anyway.

ModHouse takes both and keeps people in charge of the changes: you write the migrations,
ModHouse writes the desired state (`schema/`) from them on a real ClickHouse and proves
on every pull request that both give the same database. Around that it adds what a
shared ClickHouse needs: modules with owners and declared dependencies, the rules of a
data model, tests next to the SQL, and a deploy that knows the cluster and orders flows.

## By tool

| Tool | Model | ClickHouse | What ModHouse adds |
|---|---|---|---|
| goose, golang-migrate | imperative up/down migrations | a dialect or driver; the version table is not cluster-aware | `schema/` proven against the migrations, modules, cluster handling, tests; ModHouse reads goose's file format |
| Flyway, Liquibase | imperative, on the JVM | community or limited support | no JVM; ClickHouse objects (streams, materialized views, dictionaries) handled as such; data tests |
| clickhouse-migrations, houseplant | imperative SQL migrations | native | the desired state, modules, tests, rules |
| Atlas | declarative and versioned, generated migrations, lint, drift | in the paid plan | open source for ClickHouse; migrations written by people and proven; ownership by modules, not by authors |
| housekeeper | declarative, generated from SQL files | native; `ON CLUSTER` only in dumps | migrations by hand (backfills included), modules, variables, Down, a lock, data tests |
| chkit | schema in a TypeScript or Python DSL, generated and hand-written migrations | native, cluster-aware | SQL files instead of a DSL, no Node in the deploy; modules, variables, Down, data tests |
| chschema | declarative HCL per environment | native | migrations by hand, ownership by modules, data tests |
| dbt (dbt-clickhouse) | `SELECT` models built in batches | an adapter | the objects dbt does not model: streaming engines, materialized views that react to inserts, dictionaries, `ALTER` and backfill migrations; the two can be used together |
| MooseStack | an application framework (OLAP, streaming, workflows) | native | a schema tool for an existing ClickHouse, not a framework to build on |

## When another tool fits better

- **One application, one small schema, one server:** a plain migrator such as goose is
  enough; ModHouse pays off when several workloads or teams share a database, or when a
  cluster, streams and materialized views make the order and the proof matter.
- **You want migrations generated for you:** a declarative tool (Atlas, chkit) does that;
  ModHouse never will.
- **Your transformations are batch `SELECT` models:** dbt is built for them; keep the
  ingestion objects in ModHouse if you need both.
- **ClickHouse Cloud:** ModHouse supports self-hosted ClickHouse only, for now.
