# Use with an external migrator

Keep your migration tool and let ModHouse create new databases: a container for tests, a
CI database, a developer's copy. Running years of migrations one by one gives way to one
install of the current schema in the order of its dependencies, in parallel. The journal
of your tool comes along, so the tool finds its migrations applied and runs what is newer.

ModHouse does not know your tool: the journal is a table whose rows you declare a part of
the module ([initial data](../spec/MODULE_FORMAT.md#initial-data)). This is checked with
Goose v3.29.0, whose journal is a `MergeTree` table; any tool that decides by the rows of
a small table works the same way. Two commands create the schema, from the same
`schema/` and `schema.lock`:

| Command | Use it when |
|---|---|
| [`schema install`](../spec/CLI.md#schema-install) | ModHouse can run where the database is created: parallel, checked afterwards, with the journal |
| [`schema render`](../spec/CLI.md#schema-render) | only a ClickHouse client can: one SQL file, statement by statement; [the journal is yours](#without-initial-data) |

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

Make a module without `migrations/`: its migrations are those of your tool. Declare the
journal as initial data, and name the database variable in `dump.database_var`.

<!-- e2e -->
```bash
mkdir -p fresh/modules/shop
cd fresh
cat > modules/shop/module.yaml <<'YAML'
objects:
  schema_migrations: {initial_data: true}
YAML
cat > modhouse.yaml <<'YAML'
vars:
  CH_DB: "${CLICKHOUSE_DB}"
dump:
  database_var: CH_DB
YAML
CLICKHOUSE_DB="$SOURCE_DB" modhouse --dsn "$SOURCE_DSN" schema dump --module shop
```

Commit `modules/shop`: `schema/`, `schema.lock` and `data/schema_migrations.jsonl` belong
together. Dump again when a migration is released, from a database your tool made of all
migrations up to it. Nothing else may use that database meanwhile: the schema and the
journal are read one after the other. The same database gives the same files, so CI can
compare; a database built anew has other times in its journal.

The rows of the journal are readable for everyone who reads the repository. Look at the
file once: some tools record user names or comments.

The dump lists the variables the target must give and the values of the source it kept;
review both ([Portable schema export](PORTABLE_SCHEMA.md#3-review-and-configure-the-target)).

## 2. Create the schema of a new database

The database exists, is **empty**, and nothing else uses it until this is done: no
lock is taken. In CI give each run a database of its own; elsewhere hold the lock of
your deployment.

<!-- e2e -->
```bash
CLICKHOUSE_DB="$TARGET_DB" modhouse --dsn "$TARGET_DSN" --format json \
  schema install --module shop > install.json
grep -q '"command": *"schema install"' install.json
grep -q '"outcome": *"installed"' install.json
```

Go on only when the exit code is 0 and the document says `schema install` and
`installed`: an older ModHouse without this command is then not taken for a success, and
one that does not know initial data refuses `schema.lock`.
**On any error, create the database anew.** Never let your tool go on with a database
where the install failed: some objects may be missing
([what `result` says](../spec/CLI.md#schema-install)).

The journal is restored last, after the schema is compared with `schema.lock`, but its
table exists from the start: do not take it for a sign that the install is done.

## 3. Run the newer migrations

Start your tool as usual. It finds 1 and 2 applied and runs 3 and later; there is no
baseline to record:

<!-- e2e -->
```bash
ch_sql "$TARGET_DB" 'SELECT version FROM schema_migrations ORDER BY version'
```

<!-- e2e output -->
```text
1
2
```

Rows a migration of 1 and 2 inserted into other tables are not in the new database: load
them yourself. A small reference table that nothing reads can be initial data too.

### Without initial data

When the journal is not [supported](../spec/MODULE_FORMAT.md#initial-data) as initial data,
or ModHouse cannot run next to the database, record the baseline yourself. Name the journal
in `dump.exclude` instead of `module.yaml`, create it after the install and insert the
versions the dump includes; that number is then yours to keep.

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

## 4. Prove it

In CI, build the same version both ways, with all migrations and with steps 2–3, and compare:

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
- **data**, the rows of the journal too (an install compared those), and whether a stream or
  a refreshable view really runs;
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
- A journal in a cluster has to replicate, on one shard. Goose creates a `MergeTree`
  table, which `schema dump` refuses there.
- The data migrations insert and the order of the steps are the responsibility of the
  caller.
