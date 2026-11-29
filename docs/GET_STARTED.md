# Get started

ModHouse keeps a ClickHouse schema in git as SQL migrations and builds the rest from
them: the current schema in `schema/`, a record of what the server said about it in
`schema.lock`, the checks of a pull request and the deploy. This page takes you from an
empty folder to a first deploy.

**Which path is yours:**

| You have | Start with |
|---|---|
| a new project, no database yet | [From scratch](#from-scratch), below; then [`examples/starter`](https://github.com/gchernikov/modhouse/tree/main/examples/starter), a project with tests and CI files to copy |
| a ClickHouse database built by hand or by scripts, no migration tool | [Moving to ModHouse](guides/MIGRATING.md): `schema dump` writes the modules from the server, `adopt` takes each environment over |
| a database managed by goose or another migration tool | [From goose](guides/FROM_GOOSE.md), then [Moving to ModHouse](guides/MIGRATING.md): ModHouse reads goose's SQL files, but not its history table; `adopt` records the current state instead |

## Install

ModHouse is a single binary. Until the first release, install it from source (Go 1.26
or newer):

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest
```

For the examples below, a local ClickHouse in Docker:

```bash
docker run -d --name clickhouse -p 9000:9000 \
  -e CLICKHOUSE_DB=shop -e CLICKHOUSE_USER=default -e CLICKHOUSE_PASSWORD=secret \
  clickhouse/clickhouse-server:26.8
export MODHOUSE_DSN=clickhouse://default:secret@localhost:9000/shop
export MODHOUSE_TEST_ENVIRONMENT=true   # local only: scratch databases allowed
```

## From scratch

### 1. A project and a migration

A project is a `modhouse.yaml` and a folder of modules; a module is a folder with its
migrations. You write migrations by hand; ModHouse never generates them.

```bash
mkdir shop && cd shop && git init -b main
printf 'test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"\nbase_ref: main\n' > modhouse.yaml
mkdir -p modules/shop/migrations && touch modules/shop/module.yaml
```

`modules/shop/migrations/20260101000000_orders.sql`:

```sql
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders
(
    id UInt64,
    day Date,
    amount Decimal(18, 2)
)
ENGINE = MergeTree
ORDER BY (day, id);

-- +modhouse down
DROP TABLE IF EXISTS orders;
```

The name is the version (a UTC timestamp) and a description. `test_environment` comes
from the environment, so the same file goes to production, where it is false.

### 2. Build the schema

```bash
git add -A && git commit -m "orders"
modhouse schema refresh --module shop --base-ref HEAD
```

```text
orders.sql (table)
1 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
```

What happened: ModHouse created a scratch database on your ClickHouse, ran the schema
of the base (`--base-ref`, here empty) and the migrations in it, and wrote what the
server built:

- `modules/shop/schema/orders.sql`: the object as it is now, one file per object. This
  is what you read to know the current schema, and what a fresh database is installed
  from.
- `modules/shop/schema.lock`: what the server said about each object, its canonical DDL,
  kind, references and the order of an install. It is generated: commit it, never edit
  it.

Then it installed the written files into a second scratch database and compared the two:
a refresh that cannot prove its own result writes nothing. `--module` is needed only the
first time, when the module has no `schema/` yet.

### 3. Check, as CI will

```bash
git add -A && git commit -m "schema of orders"
modhouse check --base-ref HEAD
```

`check` runs what a pull request needs, on scratch databases: the rules (`lint`), the
proof that the base plus the new migrations equals `schema/` (`consistency`), a fresh
install as on production, and the tests. It ends with `all checks passed` and exit 0.

### 4. Deploy

```bash
modhouse install
```

```text
mode: fresh
shop: bootstrap
  schema: 1 object(s)
  migration shop/migrations/20260101000000_orders.sql (record)
```

A fresh database is installed from `schema/` (the migrations are recorded, not run). An
existing one gets only its pending migrations, under a lock against concurrent deploys,
and is verified afterwards. `modhouse status` shows what is applied.

### 5. Change the schema

Every change is a new migration, then a refresh against the branch you merge into:

`modules/shop/migrations/20260102000000_orders_status.sql`:

```sql
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new';

-- +modhouse down
ALTER TABLE orders DROP COLUMN IF EXISTS status;
```

```bash
modhouse schema refresh   # against base_ref: rewrites schema/orders.sql with the column
modhouse check            # what the pull request runs
modhouse install                          # applies the new migration
```

```text
mode: managed
shop: migrate
  migration shop/migrations/20260102000000_orders_status.sql (execute)
```

Commit the migration together with the refreshed `schema/` and `schema.lock`. Never edit
a schema file by hand: the refresh and `check` report it as edited without a migration.

## Next

- [Concepts](CONCEPTS.md): how the pieces fit, modules and layers, tests and contracts.
- [CI](guides/CI.md): the jobs of a pull request and of a deploy, with files to copy.
- [Rules](spec/RULES.md): what `lint` and `check` look for, and how to turn the checks of
  the data model on.
- [Testing](guides/TESTING.md): contracts and scenarios next to the SQL.
