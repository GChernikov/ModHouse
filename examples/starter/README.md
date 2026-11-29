# starter — a ModHouse project to start from

The smallest project laid out as ModHouse recommends: copy this folder into the
repository of your application (or make it a repository of its own) and replace the
objects with yours. It runs on one ClickHouse server; [`../shop`](../shop) shows a cluster
and every kind of object.

- **events** (layer core): the table `events` the application writes, and the view
  `v_events` others read; one migration with Down.
- **analytics** (`depends_on: [events]`, prefix `analytics__`, layer mart): events per
  day and name, a materialized view into a SummingMergeTree table.
- Tests: the contracts of `v_events` and `analytics__daily_events` (their columns) and
  a scenario of the daily counts.
- The checks of the data model are on at level `error` (`modhouse.yaml`): the mart
  `analytics__daily_events` is public, so it has a `COMMENT` on itself and its columns
  (`public_documented`) and a contract (`public_tested`, run by `modhouse check`).

## Start

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest   # Go 1.26+
docker compose up -d --wait          # ClickHouse on localhost:9000 (HTTP 8123)
```

## Walkthrough

In a git repository with this folder committed, from the folder (`main` is the branch
changes are merged into):

<!-- e2e: the block below is run by the CI of modhouse -->
```bash
set -a; . ./.env; set +a             # the connection of the local ClickHouse
modhouse lint                        # static rules, no database
modhouse plan --explain              # what install would do, and why in this order
modhouse install                     # a fresh install from schema/
modhouse test                        # the contracts and the scenario

# A change: a migration, then schema/ and schema.lock follow it.
f=modules/events/migrations/$(date -u +%Y%m%d%H%M%S)_events_source.sql
cat > "$f" <<'SQL'
-- +modhouse up
ALTER TABLE events ADD COLUMN IF NOT EXISTS source LowCardinality(String) DEFAULT '';

-- +modhouse down
ALTER TABLE events DROP COLUMN IF EXISTS source;
SQL
modhouse install                     # applies the migration
modhouse schema refresh --module events   # against base_ref of modhouse.yaml: main
modhouse check                       # what CI runs on the pull request
```

Commit the migration with `schema/` and `schema.lock`. `docker compose down -v` removes the
ClickHouse.

## Your objects

A new project has no migrations yet: remove `migrations/` and `tests/` of the example,
write your schema files into `schema/` (one object per file, the module names in
`module.yaml`), commit them, then `modhouse schema refresh --base-ref HEAD` writes
`schema.lock`, proven on a scratch database. Later changes are migrations, as above.

## Layout

```text
modhouse.yaml        rules and layers; the connection from the environment
.env                 the environment of the local ClickHouse
compose.yml          the local ClickHouse
modules/
  events/            module.yaml, schema/core/, schema.lock, migrations/, tests/
  analytics/
ci/                  jq: the JSON report of modhouse → GitLab Code Quality, GitHub annotations
.github/workflows/   modhouse check on every pull request
.gitlab-ci.yml       the same for GitLab
```

- `schema/` is the schema as it is now: a fresh database is installed from it.
  `migrations/` change existing databases; `schema refresh` writes `schema/` and
  `schema.lock` after them, and `check` proves that both ways give the same database.
- Names carry their kind (`v_`, `mv_`) and the module prefix (`analytics__`); a name
  without a layer prefix takes the layer of its folder (`schema/core/`), and rule `layer_order` checks that
  nothing reads a later layer ([POLICY.md](../../docs/guides/POLICY.md)).
- In a subfolder of a repository, `--arg dir` of the CI files is the path of `modules/`
  from the root of the repository.

## In production

The same files, other environment: `MODHOUSE_DSN` of the production database,
`MODHOUSE_TEST_ENVIRONMENT=false`, `CLICKHOUSE_HTTP_URL=` (empty: the scenarios run in
CI only). The deploy runs `modhouse install`; `modhouse plan` before it shows what it
will do ([MIGRATION_PLAYBOOK.md](../../docs/guides/MIGRATION_PLAYBOOK.md)).
