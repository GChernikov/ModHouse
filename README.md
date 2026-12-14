# ModHouse

[![CI](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml)
[![ClickHouse coverage](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2FGChernikov%2FModHouse%2Fbadges%2Fcoverage-clickhouse.json)](https://github.com/GChernikov/ModHouse/actions/workflows/nightly.yml)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

**Evolve your ClickHouse data model with confidence.**

ModHouse is an open-source, SQL-first migration tool designed specifically for ClickHouse.

Turn your migrations into an up-to-date schema, preserving their variable placeholders.
Apply migrations to existing databases. Set up new databases directly from the current schema,
without replaying migration history.

Beyond migrations, ModHouse lets you test data transformations on real ClickHouse and
enforce architectural boundaries within your data model. Start with SQL migrations and
add tests, consumer contracts, and model rules as needed.

[Website and documentation](https://modhouse.chernikovg.workers.dev/) ·
[Get started](docs/GET_STARTED.md) ·
[Switch from another migrator](docs/guides/MIGRATING.md#from-another-migration-tool)

> **Status: under development (v0.x).** No release yet; the CLI and file formats
> may change until v1.0. ModHouse is a single binary with text and JSON output.
> No service to run and no public Go API.

## From migrations to schema

Database names often differ between environments. For example, the
[shop project](examples/shop) defines a ClickHouse dictionary with a parameterized
source query. The [migration's Down section](examples/shop/modules/shop/migrations/20260401100000_dict_customers_lifetime.sql)
shows the previous definition with `LIFETIME(MIN 60 MAX 300)`. Its Up section replaces
that definition with the following:

```sql
-- 20260401100000_dict_customers_lifetime.sql
-- +modhouse up
CREATE OR REPLACE DICTIONARY dict_customers ON CLUSTER '{cluster}'
(
    `id` UInt64,
    `name` String,
    `country` String
)
PRIMARY KEY id
SOURCE(CLICKHOUSE(
    USER 'default'
    PASSWORD '${CH_PASSWORD}'
    DB '${CH_DB}'
    QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'
))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());
```

The database name and credentials can come from the environment in `modhouse.yaml`:

```yaml
vars:
  CH_DB: "${CLICKHOUSE_DB}"
  CH_PASSWORD: "${CLICKHOUSE_PASSWORD}"
dump:
  database_var: CH_DB
```

> **Test environment:** Run schema generation, `modhouse check`, consistency checks and
> destructive data tests only on a disposable ClickHouse server with
> `test_environment: true`. See [environment requirements](docs/GET_STARTED.md#install).

With the connection, topology and Git base configured, run:

```bash
modhouse schema refresh --module shop
```

The [current dictionary definition](examples/shop/modules/shop/schema/core/dict_customers.sql)
in `schema/` contains the updated lifetime and the original variable placeholders:

```sql
-- modules/shop/schema/core/dict_customers.sql (excerpt)
SOURCE(CLICKHOUSE(
    USER 'default'
    PASSWORD '${CH_PASSWORD}'
    DB '${CH_DB}'
    QUERY 'SELECT id, name, country FROM `${CH_DB}`.customers FINAL'
))
LIFETIME(MIN 300 MAX 600)
LAYOUT(HASHED());
```

For a fresh installation, ModHouse uses the current dictionary definition instead of
replaying the changes to that dictionary. The same SQL files can be deployed with different database names
and credentials. `dump.database_var` also lets ModHouse resolve the database name
in its scratch databases when proving the schema.

`schema.lock` records canonical DDL, server-confirmed dependencies and installation
order. ModHouse derives the schema on real ClickHouse. A placeholder stands in a
setting, the TTL of a table, an argument of an engine or a key of a dictionary `SOURCE`
that names the environment, and refresh writes it back by that place, whatever the
values: see [where a placeholder may stand](docs/spec/MODULE_FORMAT.md#where-a-placeholder-may-stand)
and [environment configuration](docs/guides/CONFIGURATION.md#values-from-the-environment).

## Quick start

Install the current development build (Go 1.26.12 or newer):

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest
```

Alternatively, run `make build` in a clone.

Copy the [starter project](examples/starter) into a Git repository with a `main` branch
and commit the initial files. From the project directory, start its disposable local
ClickHouse, load the connection settings and install the schema:

```bash
docker compose up -d --wait
set -a; . ./.env; set +a
modhouse install
modhouse test
```

Follow the [starter walkthrough](examples/starter/README.md) to make and validate a
schema change. ModHouse's own CI runs the walkthrough.

Choose your starting point:

- [Start from scratch](docs/GET_STARTED.md)
- [Adopt an existing database](docs/guides/MIGRATING.md)
- [Switch from another migrator](docs/guides/MIGRATING.md#from-another-migration-tool)

## How it works

1. **Define changes.** Write SQL migrations manually. Add tests and consumer contracts
   when needed.
2. **Build schema** (`modhouse schema refresh`). Derive `schema/` and `schema.lock`.
3. **Validate** (`modhouse check`). Check engineering rules and schema consistency,
   verify a fresh install, and run built-in checks and any tests you define.
4. **Deploy** (`modhouse install`). Apply pending migrations or install the current schema
   in a new environment.

### Two paths. One schema

An incremental upgrade and a fresh install should produce the same schema.
`schema refresh` applies new migrations to the base schema in a scratch database,
derives the target schema, installs it in a second scratch database and compares
the resulting objects. If the proof fails, no generated files are written.

`modhouse check` independently verifies that applying branch migrations to the base
schema reproduces the committed schema.

Both compare the canonical DDL of the objects and the facts the server reports. Values
the server hides, such as passwords, and the arguments of parameterised views, which
ClickHouse 26.11 hides, are left out of the comparison on every release; the generated
files still take them from your migrations.

## Your data model in Git

The migrations and current schema live alongside project configuration and optional tests.
An abridged layout from [examples/shop](examples/shop):

```text
examples/shop/
├── modules/
│   ├── reports/
│   └── shop/
│       ├── migrations/       # you maintain
│       ├── schema/           # ModHouse generates
│       ├── tests/            # you maintain (optional)
│       ├── module.yaml       # you maintain
│       └── schema.lock       # ModHouse generates
└── modhouse.yaml             # you maintain
```

Review migrations and resulting schema changes together in a pull request.
The same files drive validation and deployment.

## Beyond migrations

- **Data tests.** Verify the effects of migrations on existing data and test transformations
  across materialized view chains using CSV or JSONL fixtures and SQL assertions.
- **Consumer contracts.** Check the columns and types that consumers rely on, including
  queries brought in from application repositories.
- **Modules and layers.** Define ownership, exposed objects and allowed dependencies
  between modules and DWH layers. Select modules and their dependencies per environment.
- **Configurable engineering rules.** Check migration safety, naming and architectural
  boundaries. Additional data model rules can be enabled gradually: for example, checks
  for inappropriate aggregation engines, discarded malformed stream messages and unread
  tables. See [Rules](docs/spec/RULES.md).

## Deployment

- **Migration history and locking.** Apply pending migrations and serialize deployments
  to the same database by default, using Keeper on a cluster or a table on a single server.
- **Fresh installs.** Create downstream objects before activating streaming consumers,
  reducing the risk of message loss. Refreshable materialized views start after the
  required schema objects are ready, following the order in `schema.lock`.
- **Portable schema export.** Use `schema dump` to export a live schema,
  parameterize supported environment-specific values and install it in a new environment.
  Keep your existing migration tool. See [Portable schema export](docs/guides/PORTABLE_SCHEMA.md).
- **Fresh databases for another migrator.** Use `schema install` or `schema render` to
  create a new database without ModHouse's state tables. The journal of your tool comes
  along as initial data, so the tool runs only what is newer.
  See [Use with an external migrator](docs/guides/EXTERNAL_MIGRATOR.md).
- **Existing databases.** Use `schema dump` and `adopt` to bring an existing database
  under ModHouse management.
- **Environment checks.** Check prerequisites and verify deployed objects and replica
  placement.

`schema refresh` validates dependencies on ClickHouse, including an insert probe for
materialized views ([Concepts](docs/CONCEPTS.md#the-server-is-the-oracle); [tool survey](docs/research/TOOLS_SURVEY.md)).

## Where it fits into CI

| Stage | Command |
|---|---|
| Pull or merge request | `modhouse check --base-ref "$BASE"` |
| Deployment, per environment | `modhouse install` |

The [GitHub Actions](examples/starter/.github/workflows/schema.yml) and
[GitLab CI](examples/starter/.gitlab-ci.yml) examples include diagnostics in pull and
merge requests. `$BASE` is the base commit of the change; see the [CI guide](docs/guides/CI.md).

## ClickHouse compatibility

Self-hosted ClickHouse **25.5 and newer**: single servers, clusters with `ON CLUSTER`,
and `Replicated` databases. ClickHouse Cloud is not yet supported.

Versions below the minimum are rejected; untested releases trigger a warning.
See [supported and tested versions](docs/spec/VERSIONS.md).

## Documentation

Read the [documentation online](https://modhouse.chernikovg.workers.dev/) or in [`docs/`](docs/).
To serve it locally, run `make site SERVE=1`.

- [Get started](docs/GET_STARTED.md) — create a project, install the schema, and test and
  apply a migration
- [Concepts](docs/CONCEPTS.md) — how it works, modules and layers, tests, contracts,
  topologies
- [CI](docs/guides/CI.md) — the pull request and the deployment, with files to copy
- [Testing](docs/guides/TESTING.md) — contracts, scenarios, tests of migrations,
  consistency
- [Consumer contracts](docs/guides/CONTRACTS.md) — check application queries against
  schema changes
- [Configuring a project](docs/guides/CONFIGURATION.md) — single node, cluster, cluster
  of one, environments, `schema dump`
- [Portable schema export](docs/guides/PORTABLE_SCHEMA.md) — copy a live schema to another environment without changing migrators
- [Use with an external migrator](docs/guides/EXTERNAL_MIGRATOR.md) — fast new databases
  for CI and development, migrated by your own tool
- [Moving an existing database](docs/guides/MIGRATING.md) — dump, prove, adopt; from
  [Goose](docs/guides/FROM_GOOSE.md)
- [Migration playbook](docs/guides/MIGRATION_PLAYBOOK.md) — SQL templates for columns,
  MV queries, table recreation, backfills, Kafka tables, refreshable MVs
- [Schema and migration policy](docs/guides/POLICY.md) — what goes where, module boundaries, review
  checklist
- [Rules](docs/spec/RULES.md) — every check, why it exists, how to configure it
- [FAQ](docs/FAQ.md) and [comparison](docs/COMPARISON.md) with other tools

Reference: [CLI](docs/spec/CLI.md), [output and exit codes](docs/spec/OUTPUT.md),
[schema refresh](docs/spec/SCHEMA_REFRESH.md), [configuration](docs/spec/CONFIG.md),
[module format](docs/spec/MODULE_FORMAT.md), [tests](docs/spec/TESTS_FORMAT.md),
[state tables](docs/spec/STATE_TABLES.md), [supported versions](docs/spec/VERSIONS.md).

Background: [vision](docs/VISION.md), [design](docs/DESIGN.md),
[roadmap](docs/ROADMAP.md).

## Development

The [nightly coverage report](https://github.com/gchernikov/modhouse/actions/workflows/nightly.yml)
combines unit tests with integration, fault and CLI end-to-end tests on single-node
and clustered ClickHouse. The badge shows the last nightly measurement of `main`.
Download the `clickhouse-coverage` artifact for the HTML report
or run `make cover` to reproduce it.
The [CI workflow](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml)
also reports unit-test coverage as `unit-coverage`.

See the [security policy](SECURITY.md) for safe deployment and private reporting.

Requirements: Go 1.26.12+, Docker with Compose, golangci-lint v2.

```bash
make build                 # ./bin/modhouse
make lint                  # golangci-lint
make test                  # unit tests

make up-single             # ClickHouse single node (CH_VERSION=26.8 by default)
make test-integration      # integration tests (build tag integration)
make test-e2e              # CLI end-to-end tests (build tag e2e)
make down-single

make up-cluster            # 2 replicas + ClickHouse Keeper, cluster "modhouse"
make test-integration TOPOLOGY=cluster
make test-fault TOPOLOGY=cluster   # partial ON CLUSTER: stops ch2, so it runs alone
make down-cluster

make test-examples         # examples/shop on the example's ClickHouse

make test-cross            # schema.lock written on each release, adopted on every other
make up SERVER_CONFIG=odd  # a server configured unlike the defaults (docker/odd, docker/eager)

make ci-commit             # before a commit: the CI of a pull request
make ci-full               # every environment: end of a stage, before a release
make snapshot              # GoReleaser snapshot build
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache License 2.0](LICENSE)
