# Use with an external migrator

Keep your migration tool and let ModHouse create new databases: a container for tests, a
CI database, a developer's copy. Running years of migrations one by one gives way to one
install of the current schema in the order of its dependencies, in parallel. Your tool
then records its own baseline and runs what is newer.

ModHouse does not read or write the journal of your tool, run its migrations or copy
data. Two commands create the schema, from the same `schema/` and `schema.lock`:

| Command | Use it when |
|---|---|
| [`schema install`](../spec/CLI.md#schema-install) | ModHouse can run where the database is created: parallel, checked afterwards |
| [`schema render`](../spec/CLI.md#schema-render) | only a ClickHouse client can: one SQL file, statement by statement |

Neither creates the state tables of ModHouse. To manage the database with ModHouse from
then on, use [`install`](../spec/CLI.md#install) or [take it over](MIGRATING.md) instead.

The example has a reference database your tool migrates and a new one. Its tool keeps
a journal in the table `schema_migrations`. The commands use `SOURCE_DSN`, `TARGET_DSN`,
`SOURCE_DB`, `TARGET_DB`, `CH_USER`, `CH_PASSWORD` and `CH_HTTP_URL` of a disposable server,
started as in [Portable schema export](PORTABLE_SCHEMA.md#1-prepare-the-example).

<!-- e2e -->
```bash
ch_sql() {
  curl --fail-with-body --silent --show-error --user "$CH_USER:$CH_PASSWORD" \
    --data-binary "$2" "$CH_HTTP_URL/?database=$1"
}
# what your tool made of its migrations 1 and 2
ch_sql "$SOURCE_DB" 'CREATE TABLE schema_migrations (version UInt64) ENGINE = MergeTree ORDER BY version'
ch_sql "$SOURCE_DB" 'CREATE TABLE orders (id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY id'
ch_sql "$SOURCE_DB" 'CREATE TABLE totals (day Date, amount UInt64) ENGINE = SummingMergeTree ORDER BY day'
ch_sql "$SOURCE_DB" 'CREATE MATERIALIZED VIEW orders_mv TO totals AS SELECT today() AS day, amount FROM orders'
ch_sql "$SOURCE_DB" 'INSERT INTO schema_migrations VALUES (1), (2)'
```

## 1. Keep the schema in the repository

Make a module without `migrations/`: its migrations are those of your tool. Name the
journal in `dump.exclude`, and the database variable in `dump.database_var`.

<!-- e2e -->
```bash
mkdir -p fresh/modules/shop
cd fresh
touch modules/shop/module.yaml
cat > modhouse.yaml <<'YAML'
vars:
  CH_DB: "${CLICKHOUSE_DB}"
dump:
  database_var: CH_DB
  exclude: [schema_migrations]
YAML
CLICKHOUSE_DB="$SOURCE_DB" modhouse --dsn "$SOURCE_DSN" schema dump --module shop --portable
```

Commit `modules/shop` with the number of the newest migration it includes: here 2. That
number is yours to keep: the catalog does not tell it. Dump again when a migration is
released, from a database where your tool has applied everything up to it. The dump is
reproducible: the same database gives the same files, so CI can compare.

The dump lists the variables the target must give and the values of the source it kept;
review both ([Portable schema export](PORTABLE_SCHEMA.md#3-review-and-configure-the-target)).

## 2. Create the schema of a new database

The database exists, is **empty**, and nothing else uses it until step 3 is done: no
lock is taken. In CI give each run a database of its own; elsewhere hold the lock of
your deployment around steps 2 and 3.

<!-- e2e -->
```bash
CLICKHOUSE_DB="$TARGET_DB" modhouse --dsn "$TARGET_DSN" --format json \
  schema install --module shop > install.json
grep -q '"command": *"schema install"' install.json
grep -q '"outcome": *"installed"' install.json
```

Go on only when the exit code is 0 and the document says `schema install` and
`installed`: an older ModHouse without this command is then not taken for a success.
**On any error, create the database anew.** Never let your tool go on with a database
where the install failed: some objects may be missing
([what `result` says](../spec/CLI.md#schema-install)).

Without ModHouse next to the database, write the file where ModHouse is, for this very
database, and run it with a client, which stops at the first error:

```bash
CLICKHOUSE_DB="$TARGET_DB" modhouse --dsn "$TARGET_DSN" \
  schema render --module shop --out /run/secrets/shop.sql
clickhouse-client --host "$CH_HOST" --user "$CH_USER" --password "$CH_PASSWORD" \
  --multiquery < /run/secrets/shop.sql
```

The file holds the values of the variables, passwords too, and the name of the database:
it is made for one environment. Do not commit, log or cache it. Run it in one session: it
starts with `USE` and `SET`.

## 3. Record the baseline and run the newer migrations

This is your tool's part. Create its journal and record the migrations the module
includes, 1 and 2; then start the tool as usual: it runs 3 and later. Initial data a
migration inserts (reference tables) is not in the schema: load it here too.

<!-- e2e -->
```bash
ch_sql "$TARGET_DB" 'CREATE TABLE schema_migrations (version UInt64) ENGINE = MergeTree ORDER BY version'
ch_sql "$TARGET_DB" 'INSERT INTO schema_migrations VALUES (1), (2)'
```

## 4. Prove it

In CI, build the same version both ways, all migrations and steps 2–3, and compare:

<!-- e2e -->
```bash
CLICKHOUSE_DB="$TARGET_DB" modhouse diff --source "$SOURCE_DSN" --target "$TARGET_DSN"
```

Exit 0: the same objects with the same definitions; exit 2 and a diff otherwise, as
when a migration was released and the module was not dumped again. Both databases have
to be used by nobody else, on the same release of ClickHouse, and created with the
same values of the variables but the name of the database.

`diff` compares definitions as the servers show them. It does not see:

- **secrets**: the server hides them. Read through every dictionary and external table
  once (`dictGet`, `SELECT … LIMIT 1`) with the credentials of the target;
- **data**, and whether a stream or a refreshable view really runs;
- that a dictionary reads the new database and not the old one, when a value is wrong in
  both. Put a row into the new database and read it back through the dictionary.

## Limits

- `schema install` is for a new database. It refuses any other, a half-installed one too,
  and drops nothing.
- Kafka tables start to consume when their views are created, as in any install. Give a
  test environment its own brokers, topics and groups
  ([Isolate external systems](PORTABLE_SCHEMA.md#3-review-and-configure-the-target)).
- The module keeps the topology of the reference database: a schema with `ON CLUSTER` is
  not turned into one for a single server.
- The baseline, the seed data and the order of the steps are the responsibility of the
  caller.
