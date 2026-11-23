# modhouse

> modules for your ClickHouse schema

**Schema-as-code for ClickHouse teams: modules you own, migrations you can prove,
a database you can verify.**

> **Status: under development (v0.x).** Nothing is released yet; the CLI and file formats
> may change until v1.0. modhouse is a binary: it has no public Go API yet.

Several workloads — reports, integrations, analytics — often live in one ClickHouse-based
system, with their own dependencies and shared data. modhouse lets each of them evolve
without breaking the parts that already work, and proves that every environment ends up
in the declared state:

- **Modules** with `depends_on`, ownership boundaries and per-environment selection.
- **Desired state** (`schema/`) plus **human-written SQL migrations**, proven equivalent
  to it (`check consistency`). Migrations are never generated.
- **Verification** of live databases on every replica; `dump` and `adopt` to take over
  existing databases.
- **ClickHouse correctness**: cluster topology, replicated state, `ON CLUSTER`, a fresh
  install ordered by the object graph that starts flows (Kafka MVs, refreshable views)
  only when everything is built, refreshable MVs on one replica, external engines, a
  Keeper lock.
- **`schema.lock` as a build artifact**: compiled on a real ClickHouse by
  `schema refresh` (canonical DDL, kind, order class, references proven against the
  server), checked in CI, replayed by every install; the server stays the authority,
  modhouse records what it does not keep.
- **Data tests** next to the SQL: smoke, contracts, scenarios with JSONL fixtures, layer
  dependencies.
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

modhouse orders a fresh install by the object graph it proved on a real server
(`schema.lock`): every table, view and dictionary first, then the materialized views
that only react to inserts, and **the objects that start flows — Kafka and other
streaming consumers, refreshable views — in one tail at the very end, when everything
they write into exists.** Every `schema refresh` checks the graph against the server,
an insert probe included. None of the tools we surveyed
([TOOLS_SURVEY](docs/research/TOOLS_SURVEY.md)) does this; they order objects so that
`CREATE` succeeds.

## Quick start

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest   # Go 1.26+; or `make build` in a clone
```

A project is a `modhouse.yaml` and a directory of modules:

```yaml
# modhouse.yaml
connection:
  dsn: "clickhouse://default:@localhost:9000/default"
test_environment: true            # a disposable local database: fixtures, scratch databases
```

```text
modules/
  core/
    schema/events.sql             CREATE TABLE IF NOT EXISTS events (…) ENGINE = MergeTree ORDER BY …
    schema.lock                   generated: kinds, references, the order of an install
    migrations/                   changes after the first install
    tests/                        contracts and scenarios
```

```bash
git add -A && git commit -m "core: events"     # schema refresh compares with a git ref
modhouse schema refresh --base-ref HEAD         # writes schema.lock, proven on a scratch database
modhouse validate                  # static rules, no database
modhouse plan --explain            # what install would do, and why in this order
modhouse install                   # fresh install in the order of schema.lock, then verify
git add -A && git commit -m "core: schema.lock"

modhouse new migration --module core add_country
# write the change into the new file:
#   ALTER TABLE events ADD COLUMN IF NOT EXISTS country String;
modhouse install                   # applies the migration
modhouse schema refresh --module core --base-ref main   # schema/ and schema.lock follow it
modhouse test                      # smoke, contracts, scenarios, layer dependencies
```

[`examples/shop`](examples/shop) is a complete project for a ClickHouse cluster that runs
locally on one container (`docker compose up -d --wait`; its README walks through the
commands).

## Documentation

Guides:

- [Configuring a project](docs/guides/CONFIGURATION.md) — single node, cluster, cluster
  of one, environments, `dump`
- [Schema policy](docs/guides/POLICY.md) — what goes where, migrations, module
  boundaries, review checklist
- [Migration playbook](docs/guides/MIGRATION_PLAYBOOK.md) — SQL templates for columns,
  MV queries, table recreation, backfills, Kafka tables, refreshable MVs
- [Testing](docs/guides/TESTING.md) — contracts, scenarios, consistency, CI pipeline,
  Go tests
- [Moving an existing database](docs/guides/MIGRATING.md) — dump, diff, adopt; from
  another migration tool

Reference: [module format](docs/spec/MODULE_FORMAT.md),
[configuration](docs/spec/CONFIG.md), [CLI](docs/spec/CLI.md),
[tests](docs/spec/TESTS_FORMAT.md), [state tables](docs/spec/STATE_TABLES.md).

Background: [vision](docs/VISION.md), [design](docs/DESIGN.md),
[roadmap](docs/ROADMAP.md).

## Development

Requirements: Go 1.26+, Docker with Compose, golangci-lint v2.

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

make ci-local              # the whole CI pipeline locally: lint, unit, integration + e2e on
                           # the release matrix × both topologies, the server configs,
                           # the examples and test-cross (in parallel)
make snapshot              # GoReleaser snapshot build
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache License 2.0](LICENSE)
