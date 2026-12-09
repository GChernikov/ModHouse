# Get started

ModHouse uses your SQL migrations to build the current ClickHouse schema. This walkthrough
starts with an empty folder. You’ll create a project, deploy its initial schema, then
test and apply a migration to the same database.

**Choose a starting point**

| You have | Start with |
|---|---|
| an existing schema to copy into another environment, without changing your migrator | [Portable schema export](guides/PORTABLE_SCHEMA.md): export, configure and install the schema |
| a new project, no database yet | [From scratch](#from-scratch), below; then [`examples/starter`](https://github.com/gchernikov/modhouse/tree/main/examples/starter), a project with tests and CI files to copy |
| a ClickHouse database built by hand or by scripts, no migration tool | [Moving to ModHouse](guides/MIGRATING.md): `schema dump` writes the modules from the server, `adopt` takes each environment over |
| a database managed by Goose or another migration tool | [Moving to ModHouse](guides/MIGRATING.md#from-another-migration-tool) explains how to take over the database. [From Goose](guides/FROM_GOOSE.md) covers SQL file compatibility. |

## Install

ModHouse is a single binary. Until the first release, install the current development
build from source (Go 1.26.11 or newer); after the release, pin a version instead of
`@latest`:

```bash
go install github.com/gchernikov/modhouse/cmd/modhouse@latest
```

You’ll need Git and a disposable ClickHouse server. The following command starts a
server in Docker with a native port for ModHouse and an HTTP port for tests.

```bash
docker run -d --name modhouse-get-started -p 9000:9000 -p 8123:8123 \
  -e CLICKHOUSE_DB=shop -e CLICKHOUSE_USER=default -e CLICKHOUSE_PASSWORD=secret \
  clickhouse/clickhouse-server:26.8
until docker exec modhouse-get-started clickhouse-client -q 'SELECT 1' >/dev/null 2>&1
do sleep 1; done   # wait until the server answers

export MODHOUSE_DSN=clickhouse://default:secret@localhost:9000/shop
export CLICKHOUSE_HTTP_URL=http://localhost:8123   # the tests load data over HTTP
export MODHOUSE_TEST_ENVIRONMENT=true              # this container is disposable
```

!!! warning "Only on a disposable ClickHouse"
    `test_environment: true` lets ModHouse create scratch databases and lets the tests
    truncate the tables of the project. Set it for this container, a laptop or a CI
    job, never where data you keep lives: ModHouse cannot tell the difference.

When you are done, `docker rm -f modhouse-get-started` removes the container.

### Container image

Starting with the first tagged release, ModHouse will also be published as a
multi-architecture image at `ghcr.io/gchernikov/modhouse` (Linux amd64 and arm64).
Use a specific released version, not `latest`. For example, once v0.1.0 is published:

```bash
docker run --rm ghcr.io/gchernikov/modhouse:v0.1.0 version
```

The image includes Git and CA certificates. It runs as UID/GID 65532 by default.
For a local checkout, run as your own numeric user so Git trusts the repository
and generated files remain yours. Mount the entire Git checkout, including
`.git`, and use an address reachable from inside the container. For example,
with the disposable ClickHouse above and Docker on Linux:

```bash
docker run --rm --network host \
  --user "$(id -u):$(id -g)" \
  -e MODHOUSE_DSN -e CLICKHOUSE_HTTP_URL -e MODHOUSE_TEST_ENVIRONMENT \
  -v "$PWD:/workspace" \
  ghcr.io/gchernikov/modhouse:v0.1.0 check --base-ref main
```

On Docker Desktop use `host.docker.internal` instead of `localhost` in the
connection and HTTP URLs, and omit `--network host`. For a shared container
network, use the ClickHouse service name. Pass other variables your project needs
explicitly with `-e NAME` or an environment file; do not bake secrets into an image.
The working directory defaults to `/workspace`. If your project is in a subfolder,
mount the repository root and set `-w /workspace/path/to/project`.
Do not use a global Git `safe.directory=*` override; arrange matching ownership
or explicitly trust only the checkout path in a controlled CI environment.

The remaining walkthrough uses the local binary. The same ModHouse commands
work as arguments to the container.

## From scratch

### 1. A project

A project is a `modhouse.yaml` and a folder of modules. Start with the configuration
alone on `main`, the branch changes are merged into, then work on a branch:

<!-- e2e: the marked blocks of this page are run by the CI of ModHouse -->
```bash
mkdir shop && cd shop && git init -q -b main
cat > modhouse.yaml <<'YAML'
connection:
  http_url: "${CLICKHOUSE_HTTP_URL}"
test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"
base_ref: main
YAML
git add -A && git commit -qm "modhouse.yaml"
git switch -q -c orders
```

Every value that differs between environments comes from the environment, so the same
file goes to production, where `MODHOUSE_TEST_ENVIRONMENT` is false. `base_ref: main` is
what `schema refresh` and `check` compare with; CI passes the exact base commit with
`--base-ref` instead.

### 2. A migration

A module is a folder with its migrations. You write every migration by hand; ModHouse
never generates one. The name is a version and a description: by convention the
version is the UTC time of creation ([Module format](spec/MODULE_FORMAT.md#versioned-migrations)).

<!-- e2e -->
```bash
mkdir -p modules/shop/migrations && touch modules/shop/module.yaml
cat > modules/shop/migrations/20260101000000_orders.sql <<'SQL'
-- +modhouse up
CREATE TABLE IF NOT EXISTS orders
(
    id UInt64,
    day Date,
    amount Decimal(18, 2)
)
ENGINE = MergeTree
ORDER BY (day, id);

CREATE OR REPLACE VIEW daily_revenue AS
SELECT day, sum(amount) AS revenue, count() AS orders
FROM orders
GROUP BY day;

-- +modhouse down
DROP VIEW IF EXISTS daily_revenue;
DROP TABLE IF EXISTS orders;
SQL
```

### 3. Build the schema

<!-- e2e -->
```bash
modhouse schema refresh --module shop
```

<!-- e2e output -->
```text
daily_revenue.sql (view)
orders.sql (table)
2 object(s) of shop written to modules/shop/schema, 0 unchanged kept verbatim
```

ModHouse created a scratch database on your ClickHouse, installed the schema of `main`
(none yet) and ran the new migration in it, and wrote what the server built:

- `modules/shop/schema/`: every object as it is now, one file per object. This is what
  you read to know the current schema, and what a fresh database is installed from.
- `modules/shop/schema.lock`: what the server said about each object, its canonical DDL,
  kind, references and the order of an install. It is generated: commit it, never edit
  it.

Then it installed the written files into a second scratch database and compared the two
schemas: a refresh that cannot prove its result writes nothing. `--module` is needed
only the first time, when the module has no `schema/` yet.

### 4. A test

A scenario loads rows into the real objects and compares a query with the result you
expect, as CSV with a header:

<!-- e2e -->
```bash
s=modules/shop/tests/scenarios/revenue
mkdir -p $s/given $s/expect
cat > $s/given/01_orders.csv <<'CSV'
id,day,amount
1,2026-01-01,10.00
2,2026-01-01,5.50
3,2026-01-02,7.25
CSV
echo 'SELECT day, revenue, orders FROM daily_revenue ORDER BY day' > $s/expect/revenue.sql
cat > $s/expect/revenue.csv <<'CSV'
"day","revenue","orders"
"2026-01-01",15.5,2
"2026-01-02",7.25,1
CSV
```

`01_orders.csv` goes into the table named after its number, `orders`. Run what a pull
request runs:

<!-- e2e -->
```bash
modhouse check
```

<!-- e2e output -->
```text
== lint: ok
0 error(s), 0 warning(s) in 1 module(s)
== consistency: ok
shop: consistent (2 object(s))
1 module(s), 0 inconsistent
== install: ok
mode: fresh
shop: bootstrap
  schema: 2 object(s)
  migration shop/migrations/20260101000000_orders.sql (record)
== test: ok
shop: 4 passed, 0 failed
4 case(s), 0 failed
all checks passed
```

`check` runs the project rules and confirms that applying the new migrations to the
schema on `main` produces the schema in `schema/`. It also tests a fresh install in a
scratch database. This example runs smoke checks and the revenue scenario. Exit code
`0` means all steps passed. The example shows stdout. Log lines beginning with `time=`
go to stderr.

To see a test fail, change the expected revenue.

<!-- e2e exit=2 -->
```bash
perl -pi -e 's/7.25/7.30/' modules/shop/tests/scenarios/revenue/expect/revenue.csv
modhouse check
```

<!-- e2e output -->
```text
…
== test: failed
FAIL shop/scenario/revenue/revenue
    unexpected result: shop/tests/scenarios/revenue/expect/revenue.csv; - expected, + actual:
      "day","revenue","orders"
      "2026-01-01",15.5,2
    - "2026-01-02",7.30,1
    + "2026-01-02",7.25,1
shop: 3 passed, 1 failed
4 case(s), 1 failed
did not pass: test
```

The case names the query and shows the difference, the expected lines with `-` and the
result with `+`; `check` exits with 2. Put the expectation back (or fix the view, when the view is wrong):

<!-- e2e -->
```bash
perl -pi -e 's/7.30/7.25/' modules/shop/tests/scenarios/revenue/expect/revenue.csv
```

### 5. Merge and deploy

<!-- e2e -->
```bash
git add -A && git commit -qm "orders" && git switch -q main && git merge -q --ff-only orders
modhouse install
```

<!-- e2e output -->
```text
mode: fresh
shop: bootstrap
  schema: 2 object(s)
  migration shop/migrations/20260101000000_orders.sql (record)
```

A fresh database is installed from `schema/`: the migration is recorded as applied, not
run. Here the environment is the `shop` database of the same container; a real one is
another DSN, and its deployment job runs this one command. `modhouse status` shows what
is applied.

### 6. Change the schema

To change the installed schema, write a new migration on a branch and run `schema refresh`.

<!-- e2e -->
```bash
git switch -q -c status
cat > modules/shop/migrations/20260102000000_orders_status.sql <<'SQL'
-- +modhouse up
ALTER TABLE orders ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new';

-- +modhouse down
ALTER TABLE orders DROP COLUMN IF EXISTS status;
SQL
modhouse schema refresh   # rewrites schema/orders.sql with the column
modhouse check            # what the pull request runs
git add -A && git commit -qm "status" && git switch -q main && git merge -q --ff-only status
modhouse install          # applies the new migration
```

<!-- e2e output -->
```text
orders.sql (table)
2 object(s) of shop written to modules/shop/schema, 1 unchanged kept verbatim
…
all checks passed
mode: managed
shop: migrate
  migration shop/migrations/20260102000000_orders_status.sql (execute)
```

The second `install` applies the pending migration to the same database. It takes a
deployment lock and verifies the schema objects afterwards. Commit the migration with
both `schema/` and `schema.lock`. After installing a module, change its schema through
[migrations](FAQ.md#can-i-edit-a-file-in-schema).

## Next

- [Concepts](CONCEPTS.md): how the pieces fit, modules and layers, tests and contracts.
- [CI](guides/CI.md): the jobs of a pull request and of a deployment, with files to copy.
- [Rules](spec/RULES.md): what `lint` and `check` look for, and how to turn the checks of
  the data model on.
- [Testing](guides/TESTING.md): contracts and scenarios next to the SQL.
