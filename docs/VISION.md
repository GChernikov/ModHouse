# modhouse — Vision

**SQL-first data model engineering for ClickHouse.**

Write SQL migrations and tests. modhouse handles the workflow: it builds the schema from
the migrations on a real server, checks it against the rules of the data model, tests
it and deploys it.

---

## Problem

Several workloads — reports, integrations, analytics — live in one ClickHouse-based
system, with their own dependencies and shared data. modhouse lets each of them evolve
without breaking the parts that already work, and proves that every environment ends
up in the declared state.

A ClickHouse DWH is not one service's database. It is a shared platform layer:
ingestion, canonical data, reporting marts, outbound integrations. Different teams own
different parts; environments enable different parts. Typical setups break down in the
same places:

- The current definition of an object is not readable anywhere — it is spread across an
  old dump and dozens of migrations.
- Migrations are written in a general-purpose language around SQL strings, so data
  engineers depend on backend developers and their stack.
- Nothing proves that a fresh install and an upgraded environment end up with the same
  schema, or that production still matches the repository.
- Ownership boundaries (who may depend on whom, who may change what) are conventions,
  not checks.
- ClickHouse specifics (`ON CLUSTER`, replicated engines, quorum, external engines,
  ordering of MVs and their targets, RMVs that cannot run `ON CLUSTER`) are handled ad
  hoc in every project.
- Tests of transformations live in an application test suite, not next to the SQL.

## Target users

- **Data / analytics engineers** — primary users; work in SQL and YAML only.
- **Platform / backend engineers** — wire modhouse into CI/CD, extend it, embed it.

Typical setting: self-hosted ClickHouse, several environments, often several teams or
domains in one database — whatever the ingestion technology.

## Product core: five pillars

| Pillar | Contents |
|---|---|
| **Ownership** (key feature) | modules with `depends_on`, unique object names, no writes to other modules' objects, layer dependency check, public objects of a module, optional prefixes, module sets per environment |
| **Proof** | desired state (`schema/`) + human-written migrations; the tool proves `schema(base) + migrations(head) == schema(head)` |
| **Reality** | `verify` (missing objects, replica placement), the objects to bootstrap compared with `schema.lock` before install, `dump` + `adopt` for existing databases |
| **ClickHouse correctness** | cluster topology, replicated state, quorum, ordering by the object graph, idempotent DDL, external-engine handling, dry-run |
| **Data model** | layers (raw → staging → core → mart) and what each may read, naming, checks of the model on the facts the server gives (an aggregation writes into an aggregating engine, a stream keeps its broken messages, one writer per table, nothing built and left unread, public objects documented and tested); turned on in a new project, off by default so that a takeover is not noisy |

Supporting: data tests (contracts, scenarios), `${VAR}` substitution, CI reports, a
single binary configured by `modhouse.yaml`.

Principles:

- **Analyse and warn; never generate migrations.** On ClickHouse an innocent-looking
  change can rewrite a huge table. Engineers write migrations; modhouse verifies them.
- **Ingestion-agnostic.** modhouse manages objects and their order, not pipelines.
  Kafka, RabbitMQ, NATS, S3Queue, CDC or batch inserts from a service are all fine.
- **No vendor specifics.** Conventions of a particular company (folder names, prefixes,
  naming patterns) are configuration in the consuming repository, not code in modhouse.
- **Progressive adoption.** Level 0 is a plain directory of SQL migrations with zero
  configuration; schema, modules and tests are added when needed.
- **Small core, configuration over code.** modhouse is a binary; what a project adds
  (naming, layers, the exceptions of its objects, its own rules in v0.2) is
  configuration. A Go API is opened only
  when a use needs it (ROADMAP, "Public API").
- **The server knows, modhouse records.** ClickHouse is the authority on DDL, on the
  dependencies it tracks and on what is valid; modhouse adds what it does not keep: the
  record of the result, the order of creation, which objects start data flows, the
  boundaries between modules and a reproducible install. `schema.lock` is a
  versioned **build artifact**: `schema refresh` compiles `schema/` on a real server
  (canonical DDL, kind, class, order with the reason of every edge), CI checks it is
  up to date, and every install replays it.

## Progressive adoption

| Level | User has | Gets |
|---|---|---|
| 0. Migrator | a directory of `.sql` migrations | cluster-aware state, `${VAR}`, plan/status, dry-run |
| 1. Desired state | + `schema/` | fresh installs from schema, `check consistency`, `verify`, `dump` |
| 2. Modules | + several modules | dependencies, ownership rules, module sets per environment |
| 3. Tests | + `tests/` | contracts, scenarios, layer checks, CI reports |

## Ways to use it

1. **Out of the box** — own repository with `modules/`, `modhouse.yaml`, tests and CI
   (GitLab, GitHub or other); released binary or image; no Go code. `modhouse init`
   scaffolds such a repository.
2. **Independent tooling** — module format, state tables and JSON outputs are
   documented contracts.

Embedding (a Go service applying migrations from `embed.FS`) and wrapping (own CLI
with extra commands) need a public Go API: not before it is designed (ROADMAP, "Public
API").

## Scope

In scope:

- Lifecycle of ClickHouse objects: tables, views, materialized and refreshable
  materialized views, dictionaries, external engine tables.
- Desired state plus versioned migrations, including SQL backfills.
- Modules with dependencies, ownership, public objects, selective installation.
- Static validation without a database.
- Data-driven tests: smoke, contracts, scenarios, module dependencies, consistency.
- Cluster awareness and verification on all replicas.
- Taking over existing databases (`dump`, `adopt`).
- CI integration through machine-readable output.

Out of scope (not planned):

- Provisioning and configuring ClickHouse servers, clusters, Keeper.
- Users, roles, grants, quotas, row policies, settings profiles.
- Kafka topics and other external resources; validation of engine settings and naming
  of topics, consumer groups, queues, S3 paths.
- Scheduling and orchestration of pipelines (Airflow, Dagster, dbt runs).
- Automatic generation of migrations from a schema diff.
- Down migrations in production and automatic rollback (optional `Down` sections are
  supported only on environments that allow rollback, e.g. acceptance stands).
- Production data quality monitoring; backups and restore.
- Databases other than ClickHouse; several databases per project.
- HTTP API / UI.

## Use cases

Typical modules in a ClickHouse-based system and how modhouse protects them:

| Module | Typical breakage | How modhouse helps |
|---|---|---|
| Ingest / core | raw parsing changed, every consumer breaks silently | `single_consumer`, contracts on canonical tables, dependants' tests |
| Reference data (dictionaries) | dictionary layout changed, `dictGet` breaks elsewhere | contracts on dictionaries, dependants' tests |
| Reports / BI marts | reporting service fails after a DWH release | contracts as the service's interface, runnable in the service's CI |
| Integrations / exports | partner payload changes; needed only in some environments | scenarios with expected JSON; module sets |
| Audit / compliance | someone alters or truncates an immutable log | `no_foreign_writes`, contracts on columns and TTL |
| Regulatory reporting | needed only in licensed environments | module sets per jurisdiction, reference-file scenarios |
| Finance / reconciliation | a backfill duplicated data | backfill migrations tested on fixtures; risk in `plan` |
| Risk / antifraud features | broken aggregation leads to wrong decisions | contracts as the service interface |
| Product analytics | another team creates a table with the same name | `unique_object_names`, prefixes |
| Logs / observability | heavy logs changed "on the way" | separate module; layer check |
| DS / ML sandbox | production reports depend on an experiment | `public: []` |

## Positioning

SQL-first: everything a data engineer writes is SQL (migrations, schema files, the
queries of tests) with CSV, JSONL and YAML around it; no general-purpose language. Data
model engineering: modhouse checks the model, not only the migrations, against the facts
the server gives.

Young ClickHouse-native tools (housekeeper, chkit, chschema) and Atlas go the
declarative / auto-diff way; classic migrators (goose, golang-migrate,
clickhouse-migrations) know nothing about desired state, modules or tests. Atlas Pro has
drift detection, lint, data tests and an author-based (GitHub) ownership policy, but no
module model. modhouse's niche: module-based ownership of reads and writes with a
dependency graph, human-written migrations proven against a desired state, external
engines as first-class objects, a lock compiled by the server instead of guessed from
the text, data-engineer-friendly tests — free and open source
(Atlas: ClickHouse is Pro only) and CI-agnostic. Complements dbt rather than replacing
it.

Details: [research/ALTERNATIVES.md](research/ALTERNATIVES.md).

## Promotion

A first production adoption; the repository is public but not promoted until
then. Afterwards: ClickHouse docs "Schema migration tools" page, `awesome-clickhouse`,
ClickHouse community chats, Habr / dev.to articles, meetups.
