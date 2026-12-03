# ModHouse

[![CI](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml)
[![ClickHouse coverage](https://img.shields.io/endpoint?url=https%3A%2F%2Fraw.githubusercontent.com%2FGChernikov%2FModHouse%2Fbadges%2Fcoverage-clickhouse.json)](https://github.com/GChernikov/ModHouse/actions/workflows/nightly.yml)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

**Evolve your ClickHouse data model with confidence.**

ModHouse is an open-source, SQL-first migration tool designed specifically for ClickHouse.

Turn your migrations into an up-to-date schema, preserving variable placeholders. Apply
pending migrations to existing databases and deploy new ones without replaying migration
history.

Beyond migrations, you can test data transformations on real ClickHouse and enforce
architectural boundaries within your data model. Start with SQL migrations and add tests,
consumer contracts, and model rules as needed.

[Website and documentation](https://modhouse.chernikovg.workers.dev/) ·
[Get started](docs/GET_STARTED.md) ·
[Switch from another migrator](docs/guides/MIGRATING.md#from-another-migration-tool)

> **Status: under development (v0.x).** Nothing is released yet; the CLI and file formats
> may change until v1.0. ModHouse is a single binary with text and JSON output, not a
> service. It has no public Go API.

## How it works

You write SQL migrations by hand. ModHouse derives the current schema; it does not
generate migrations.

1. **Define changes.** Write SQL migrations and, optionally, tests and consumer contracts.
2. **Build the schema** (`modhouse schema refresh`). Derive `schema/` and `schema.lock`
   from migrations on real ClickHouse.
3. **Validate** (`modhouse check`). Check schema consistency, run enabled model rules,
   verify a fresh install, and run tests and contracts when defined.
4. **Deploy** (`modhouse install`). Apply pending migrations to existing databases or
   install the generated schema directly into new ones.

Keep migrations and the generated schema together in Git to review both the changes
and the resulting schema in a pull request.

## Two paths. One schema

An incremental upgrade and a fresh install should produce the same schema.
`schema refresh` applies new migrations to the base schema in a scratch database,
derives the target schema, installs it in a second scratch database and compares
the resulting objects. A refresh that cannot prove its result writes nothing.

- **`schema/`** — current DDL, one file per object, used for fresh installations.
- **`schema.lock`** — canonical DDL, object kinds, server-confirmed references and
  dependency-aware installation order.
- **Variable placeholders** — preserved in generated DDL so the same schema can be
  deployed with environment-specific values. See the
  [supported placeholder forms and limitations](docs/spec/SCHEMA_REFRESH.md#files-from-the-history).

## Beyond migrations

- **Data tests on real ClickHouse.** Verify object presence, test migrations against
  existing data, and test transformations with CSV or JSONL fixtures and SQL assertions.
- **Consumer contracts.** Check the columns and types that consumers depend on,
  including queries brought in from application repositories.
- **Modules and layers.** Define ownership, exposed objects, module dependencies and
  allowed dependencies between DWH layers.
- **Configurable model rules.** Check naming, migration safety and ClickHouse-specific
  engineering practices. Model rules are off by default and can be introduced gradually.
- **CI integration.** A single command checks a proposed change on a disposable
  ClickHouse server. [GitHub Actions](examples/starter/.github/workflows/schema.yml)
  and [GitLab CI](examples/starter/.gitlab-ci.yml) examples include diagnostics in
  pull and merge requests.

## Deployment

- **Existing databases.** Apply pending migrations, track migration history, and
  prevent concurrent deployments to the same database with a lock by default.
- **New databases.** Install the current schema without replaying migration history.
  Streaming consumers and refreshable materialized views are activated after their
  downstream objects are ready, using the dependency order in `schema.lock`.
- **Adoption.** Use `schema dump` and `adopt` to bring an existing database under
  ModHouse management, including databases managed by another migrator.
- **Environment checks.** Verify deployed objects and replica placement.

`schema refresh` validates object dependencies on ClickHouse, including an insert
probe for materialized views. See [Concepts](docs/CONCEPTS.md#the-server-is-the-oracle)
and the [tool survey](docs/research/TOOLS_SURVEY.md).

## ClickHouse compatibility

Self-hosted ClickHouse **25.5 and newer**: single servers, clusters with `ON CLUSTER`,
and `Replicated` databases. ClickHouse Cloud is not yet supported.

See [supported and tested versions](docs/spec/VERSIONS.md) for the compatibility matrix.

## Quick start

Install the current development build (Go 1.26.11 or newer):

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest
```

A project contains a configuration file, modules, SQL migrations, generated schema
files and optional tests. For example, the starter project has this structure (abridged):

```text
examples/starter/
├── modules/
│   ├── analytics/
│   └── events/
│       ├── migrations/
│       ├── schema/
│       ├── tests/
│       ├── module.yaml
│       └── schema.lock
└── modhouse.yaml
```

Choose your starting point:

- **Try the starter project.** Follow the walkthrough in [`examples/starter`](examples/starter)
  using its local ClickHouse in Docker. It includes tests and CI configuration.
- **Start from scratch.** Follow [Get started](docs/GET_STARTED.md) to create a project,
  generate a schema, verify it and deploy a migration.
- **Adopt an existing database.** Follow [Moving to ModHouse](docs/guides/MIGRATING.md)
  to adopt a database or [switch from another migration tool](docs/guides/MIGRATING.md#from-another-migration-tool).

[`examples/shop`](examples/shop) demonstrates a clustered ClickHouse data model with
streaming inputs, dictionaries, materialized views, and consumer contracts.

Run schema generation and data tests only on a disposable ClickHouse server. See
[Get started](docs/GET_STARTED.md#install) for the environment requirements.

## Documentation

The documentation is the Markdown of [`docs/`](docs/), also built as a site
(`make site SERVE=1`).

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

Requirements: Go 1.26.11+, Docker with Compose, golangci-lint v2.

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
