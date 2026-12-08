# Copy a ClickHouse schema between environments

Export the schema of a running ClickHouse database and deploy it to another environment
with its own configuration. ModHouse automatically parameterizes supported
environment-specific values. You can keep your existing migration tool.

Use this to prepare a local development database, create an isolated CI or staging
environment, or take a SQL snapshot of a live schema. No migration history or adoption
of the source database is needed. The dump contains object definitions, not table data.

The following example uses two databases on a single disposable ClickHouse server.
The source has a table and a dictionary with a local ClickHouse source; the target is
empty. For your own database, use its actual topology and review the dump before deploying.

## 1. Prepare the example

Install ModHouse as described in [Get started](../GET_STARTED.md#install). Start a
separate disposable server (native port 19000):

```bash
docker run -d --name modhouse-portable -p 127.0.0.1:19000:9000 \
  -e CLICKHOUSE_DB=source_db -e CLICKHOUSE_USER=default \
  -e CLICKHOUSE_PASSWORD=demo_password clickhouse/clickhouse-server:26.8
until docker exec modhouse-portable clickhouse-client --user default \
  --password demo_password -q 'SELECT 1' >/dev/null 2>&1
do sleep 1; done

docker exec -i modhouse-portable clickhouse-client --user default \
  --password demo_password --database source_db --multiquery <<'SQL'
CREATE DATABASE target_db;
CREATE TABLE countries (id UInt64, name String)
ENGINE = MergeTree ORDER BY id;
INSERT INTO countries VALUES (1, 'France');
CREATE DICTIONARY dict_countries (id UInt64, name String)
PRIMARY KEY id
SOURCE(CLICKHOUSE(USER 'default' PASSWORD 'demo_password'
                  DB 'source_db' TABLE 'countries'))
LIFETIME(0) LAYOUT(FLAT());
SQL
```

The credentials here are only for this disposable example. In a real environment use
your own credentials, supplied securely rather than committed to files.

Prepare an empty ModHouse project. A single module is enough; no migrations are needed:

```bash
mkdir -p portable-schema/modules/shop
cd portable-schema
touch modules/shop/module.yaml
cat > modhouse.yaml <<'YAML'
vars:
  CH_DB: "${CLICKHOUSE_DB}"
dump:
  database_var: CH_DB
YAML

export CLICKHOUSE_DB=source_db
export MODHOUSE_DSN=clickhouse://default:demo_password@localhost:19000/source_db
```

The `dump.database_var` setting tells ModHouse how to preserve the database name
where the DDL requires it, including the dictionary source.

## 2. Export the source schema

```bash
modhouse schema dump --module shop --portable
```

ModHouse reads the source catalog and writes:

```text
modules/shop/
  module.yaml
  schema/
    countries.sql
    dict_countries.sql
  schema.lock
```

The dictionary's generated SQL contains a source like this (excerpt):

```sql
SOURCE(CLICKHOUSE(
    USER 'default'
    PASSWORD '${DICT_COUNTRIES_SOURCE_PASSWORD}'
    DB '${CH_DB}'
    TABLE 'countries'
))
```

The dump report lists `DICT_COUNTRIES_SOURCE_PASSWORD` as required: the server hides
its value. `CH_DB` is the database variable already configured in the project.
The SQL files retain placeholders; the lock records canonical DDL and dependencies.

The dump also reports discovered infrastructure dependencies and unclassified objects.
For machine-readable output, use `--format json` and read the `portable` field.
It does not automatically edit `modhouse.yaml`.

Use a separate project for exports: a full dump replaces the module's previous
schema inventory. When exporting from a database managed by another migrator,
exclude its metadata tables with `--objects` or module prefixes as needed.

## 3. Review and configure the target

Replace the example's configuration with:

```bash
cat > modhouse.yaml <<'YAML'
vars:
  CH_DB: "${CLICKHOUSE_DB}"
  DICT_COUNTRIES_SOURCE_PASSWORD: "${DICT_PASSWORD}"
dump:
  database_var: CH_DB
YAML

export CLICKHOUSE_DB=target_db
export DICT_PASSWORD=demo_password
export MODHOUSE_DSN=clickhouse://default:demo_password@localhost:19000/target_db
```

The generated SQL and lock do not need to be changed for this example. The same
dictionary now points at `target_db` and receives the supplied password. For a real
dump, check each reported variable, replace source-specific addresses, and supply
required secrets and URLs from the target environment. Review the SQL for values
that were not automatically parameterized before sharing or committing it.

!!! warning "Isolate external systems"
    A portable dump may retain Kafka topics, consumer group names, users and values
    inside arbitrary SQL expressions. Installing objects can start consumers or
    refreshable views. Review all endpoints, credentials, topics, groups and other
    external inputs before deploying to a test environment. Do not connect it to
    production streams or services unintentionally.

## 4. Install the schema

Confirm that the connection now points to the empty target database:

```bash
modhouse plan
modhouse install
modhouse verify
```

The installer creates the objects in dependency order, creates ModHouse's state
tables in the target, and verifies object presence. The source stays under its
existing management. No `adopt`, migration history or `schema refresh` is required
for this one-time installation.

The target table starts empty. To demonstrate that the dictionary reads from the
target rather than the source, insert a different row into the target and reload it:

```bash
docker exec -i modhouse-portable clickhouse-client --user default \
  --password demo_password --database target_db --multiquery <<'SQL'
INSERT INTO countries VALUES (1, 'Germany');
SYSTEM RELOAD DICTIONARY dict_countries;
SELECT dictGet('target_db.dict_countries', 'name', toUInt64(1));
SQL
```

The expected result is `Germany`, not the source value `France`. This is a
functional demonstration, not a data restore.

When finished, remove the disposable server with `docker rm -f modhouse-portable`.
Keep the generated project only if you need it.

## What is portable, and what needs review

| Automatically handled in supported positions | Still your responsibility |
|---|---|
| Hidden credentials and supported URLs become required variables | Supply target secrets and URLs securely |
| Supported service addresses become variables; the report includes source values | Override addresses for the target |
| Local database references can use the configured database variable | Configure `dump.database_var` and its value |
| Named infrastructure dependencies are reported | Provide compatible clusters, storage policies, named collections and other prerequisites |
| Unknown engines or dictionary sources are listed for review | Inspect them and all remaining environment-specific values |

For example, a Kafka broker address in a supported `Kafka` engine setting is
parameterized, but its topic and consumer group are not automatically changed.
A dump is not a guarantee that all secrets or environment-specific values have
been removed. If a hidden value cannot be represented at a supported position,
the portable dump refuses rather than writing an unusable definition.

The workflow copies object definitions to a compatible environment; it does not
copy data, users, grants, stream offsets or server configuration, convert arbitrary
topologies, or synchronize an already installed schema on subsequent dumps.
In a cluster it reads the catalog of the connected server.

See the [portable dump specification](../spec/CLI.md#portable-dump) for the exact
supported positions, report fields and refusal conditions. See
[Configuration](CONFIGURATION.md#dump) for database variables and replicated-engine
settings.

## Next steps

Keep your current migrator and use ModHouse only for fresh environments, or add
[tests](TESTING.md) against a disposable copy. If you later decide to manage
migrations with ModHouse, follow [Moving to ModHouse](MIGRATING.md).
