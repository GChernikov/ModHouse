# ModHouse

[![CI](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml)
[![ClickHouse coverage](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fapi.github.com%2Frepos%2FGChernikov%2FModHouse%2Fcommits%2Fmain%2Fcheck-runs%3Fcheck_name%3Dcoverage%252Fclickhouse%26status%3Dcompleted&query=%24.check_runs%5B0%5D.output.title&label=ClickHouse+coverage&color=blue)](https://github.com/GChernikov/ModHouse/actions/workflows/nightly.yml)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

**SQL-first data model engineering for ClickHouse.**

You write SQL migrations and tests. ModHouse builds the current schema from your
migrations and checks data transformations on a real ClickHouse server. It installs
the schema directly in new environments and applies pending migrations to existing ones.

> **Status: under development (v0.x).** Nothing is released yet; the CLI and file formats
> may change until v1.0. ModHouse is a binary: it has no public Go API yet.

Reports, integrations, and other workloads often share a ClickHouse database. ModHouse
lets you define what each workload owns and check how a schema change affects the others.

- **Modules** with `depends_on`, ownership boundaries and per-environment selection.
- **Schema consistency.** `check consistency` compares a fresh install of `schema/`
  with an upgrade using your migrations. Both run in scratch databases.
- **Existing databases.** `verify` checks object presence and replica placement.
  Use `schema dump` and `adopt` to bring an existing database under ModHouse management.
- **ClickHouse topologies.** Support for single servers, clusters with `ON CLUSTER`,
  and `Replicated` databases, including external engines and refreshable materialized
  views that run on one replica.
- **Deployment locks.** By default, a lock serializes deployments to the same database.
  It uses Keeper on a cluster and a table on a single server.
- **`schema.lock` as a build artifact**: compiled on a real ClickHouse by
  `schema refresh` (canonical DDL, kind, order class, references proven against the
  server), checked in CI, replayed by every install; the server stays the authority,
  ModHouse records what it does not keep.
- **Rules of the data model**: layers (raw → staging → core → mart) and what each may
  read, naming, and checks on the facts the server gives: an aggregation writes into an
  aggregating engine, a stream keeps its broken messages, one writer per table, nothing
  built and left unread, public objects documented and tested. A new project turns them
  on ([`examples/starter`](examples/starter)); they are off by default, so that a
  takeover of an existing schema is not noisy.
- **Data tests** next to the SQL: smoke, contracts, scenarios as folders of CSV, JSONL
  and SQL, module dependencies; the real queries of the applications that read the
  schema, brought in from their repositories, as contracts.
- **A single binary** with JSON output; works in any CI.

## Start data flows after their targets are ready

A new environment may connect to live Kafka topics or run scheduled refreshes as
soon as it comes online. If a consumer starts before its downstream tables and views
exist, those objects can miss messages. A refreshable view can also run before its
sources are ready.

On a fresh install, ModHouse uses the dependency order in `schema.lock` to build the
schema before activating streaming consumers and refreshable materialized views.
`schema refresh` validates the object dependencies on ClickHouse, including an insert
probe for materialized views. See [Concepts](docs/CONCEPTS.md#the-server-is-the-oracle)
and the [tool survey](docs/research/TOOLS_SURVEY.md).

## Quick start

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest   # Go 1.26.11+; or `make build` in a clone
```

A project is a `modhouse.yaml` and a directory of modules:

```text
modhouse.yaml                     rules and layers; the connection from the environment
modules/
  events/
    schema/events.sql             CREATE TABLE IF NOT EXISTS events (…) ENGINE = MergeTree ORDER BY …
    schema.lock                   generated: kinds, references, the order of an install
    migrations/                   changes after the first install
    tests/                        contracts and scenarios
  analytics/
    module.yaml                   depends_on: [events]
```

Start from [`examples/starter`](examples/starter): copy it into your repository, start its
ClickHouse (`docker compose up -d --wait`) and follow the walkthrough of its README —
install, test, a migration, `schema refresh`, `check` — which the CI of ModHouse runs as
it is. It also has the CI of a pull request for GitHub and GitLab.
[`examples/shop`](examples/shop) is a complete project for a ClickHouse cluster that runs
locally on one container, with every kind of object.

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
and clustered ClickHouse. The badge shows the result for the current `main` commit after it
has been measured. Download the `clickhouse-coverage` artifact for the HTML report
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
