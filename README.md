# ModHouse

[![CI](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml/badge.svg?branch=main&event=push)](https://github.com/gchernikov/modhouse/actions/workflows/ci.yml)
[![ClickHouse coverage](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fapi.github.com%2Frepos%2Fgchernikov%2Fmodhouse%2Fcommits%2Fmain%2Fstatus&query=%24.statuses%5B%3F%28%40.context%3D%3D%27coverage%2Fclickhouse%27%29%5D.description&label=ClickHouse+coverage&color=blue)](https://github.com/gchernikov/modhouse/actions/workflows/nightly.yml)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

**SQL-first data model engineering for ClickHouse.**

Write SQL migrations and tests. ModHouse handles the workflow: it builds the schema from
the migrations on a real server, checks it against the rules of the data model, tests
it and deploys it.

> **Status: under development (v0.x).** Nothing is released yet; the CLI and file formats
> may change until v1.0. ModHouse is a binary: it has no public Go API yet.

Several workloads — reports, integrations, analytics — often live in one ClickHouse-based
system, with their own dependencies and shared data. ModHouse lets each of them evolve
without breaking the parts that already work, and proves that every environment ends up
in the declared state:

- **Modules** with `depends_on`, ownership boundaries and per-environment selection.
- **Desired state** (`schema/`) plus **human-written SQL migrations**, proven equivalent
  to it (`check consistency`). Migrations are never generated.
- **Verification** of live databases on every replica; `schema dump` and `adopt` to take over
  existing databases.
- **ClickHouse correctness**: cluster topology, replicated state, `ON CLUSTER`, a fresh
  install ordered by the object graph that starts flows (Kafka MVs, refreshable views)
  only when everything is built, refreshable MVs on one replica, external engines, a
  lock against concurrent deployments (Keeper on a cluster, a table on a single server).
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

## A fresh install that loses no data

Picture a new environment — a staging copy, a new region, a disaster-recovery cluster —
connected to **live flows** from the first minute: Kafka topics already full of
messages, a refreshable view due to run, a source that pushes rows. In ClickHouse a
flow starts the moment its object exists: a Kafka table with a materialized view
starts consuming, a refreshable view runs its first refresh. A migration tool that
creates objects in file order, or in the order that merely lets each `CREATE`
succeed, lets the consumer start while the tables and views downstream are still
missing: the messages are committed and never reach them, and the first refresh
reads half-built sources.

ModHouse orders a fresh install by the object graph it proved on a real server
(`schema.lock`): every table, view and dictionary first, then the materialized views
that only react to inserts, and **the objects that start flows — Kafka and other
streaming consumers, refreshable views — in one tail at the very end, when everything
they write into exists.** Every `schema refresh` checks the graph against the server,
an insert probe included. None of the tools we surveyed
([TOOLS_SURVEY](docs/research/TOOLS_SURVEY.md)) does this; they order objects so that
`CREATE` succeeds.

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

- [Get started](docs/GET_STARTED.md) — from an empty folder to a first deployment; the
  three ways to start
- [Concepts](docs/CONCEPTS.md) — how it works, modules and layers, tests, contracts,
  topologies
- [CI](docs/guides/CI.md) — the pull request and the deployment, with files to copy
- [Testing](docs/guides/TESTING.md) — contracts, scenarios, tests of migrations,
  consistency
- [Contracts of consumers](docs/guides/CONTRACTS.md) — the queries of applications as
  contracts of the schema
- [Configuring a project](docs/guides/CONFIGURATION.md) — single node, cluster, cluster
  of one, environments, `schema dump`
- [Moving an existing database](docs/guides/MIGRATING.md) — dump, prove, adopt; from
  [goose](docs/guides/FROM_GOOSE.md)
- [Migration playbook](docs/guides/MIGRATION_PLAYBOOK.md) — SQL templates for columns,
  MV queries, table recreation, backfills, Kafka tables, refreshable MVs
- [Schema and migration policy](docs/guides/POLICY.md) — what goes where, module boundaries, review
  checklist
- [Rules](docs/spec/RULES.md) — every check, why it exists, how to configure it
- [FAQ](docs/FAQ.md) and [comparison](docs/COMPARISON.md) with other tools

Reference: [CLI](docs/spec/CLI.md), [configuration](docs/spec/CONFIG.md),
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
