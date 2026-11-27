# shop — a modhouse project for a ClickHouse cluster

Two modules of an online shop:

- **shop** — `customers` (ReplacingMergeTree), `raw_orders` (written from Kafka by `mv_raw_orders`), the dictionary `dict_customers`,
  the view `v_orders_enriched`, and a Kafka source `kafka_orders` with its MV in the
  folder `kafka/` (the table is tagged `external` by its engine, the MV through its
  reference).
- **reports** (`depends_on: [shop]`, prefix `reports__`) — daily revenue per country (an MV
  into a SummingMergeTree table), a parameterised view over it, and a daily customer
  snapshot by a refreshable MV.

The SQL is written for a production cluster: `ON CLUSTER '{cluster}'` and `Replicated*`
engines. Locally it runs on a **cluster of one**: [`compose.yml`](compose.yml) starts one
ClickHouse server that runs ClickHouse Keeper in-process and declares itself as the only
replica of the cluster `shop` ([`clickhouse/cluster-of-one.xml`](clickhouse/cluster-of-one.xml)).
The same files go to every environment; only the connection and `vars` differ.

## Quick start

```bash
cd examples/shop
docker compose up -d --wait        # ClickHouse on localhost:19000 (HTTP 18123)

modhouse lint                   # static rules, no database
modhouse plan --explain             # what install would do, and why in this order
modhouse install                    # fresh install from schema/
modhouse verify                     # every object present (the RMV on one replica)
modhouse test                       # smoke, contracts, scenarios, layer dependencies
modhouse status

docker compose down -v
```

The Kafka objects are created without a broker; ClickHouse only logs connection errors.
An environment without Kafka leaves them out with `--skip-tag external` on every
command (`install`, `verify`, `test`): the tag selects objects per run, it is not
remembered. Migrations always run: an upgrade through the migrations that pause the
stream (`20260301100000` to `…100300`) fails there, `ATTACH` of an MV that was never
created is refused (playbook, "Pause a stream"); a fresh install only records them.

The order of a fresh install comes from `schema.lock`: each module's tables, the
dictionary and the views, then the MV into `reports__daily_revenue`; the flows — the Kafka
MV of shop and the refreshable view of reports — come last, in one tail after both
modules are built, so the daily revenue sees every order the Kafka MV brings in.

## Layout

Object names carry their kind (`v_`, `mv_`, `rmv_`, `dict_`, `kafka_`), in reports after
the module prefix `reports__` (module, two underscores, kind), as recommended in
[POLICY.md](../../docs/guides/POLICY.md#naming): without phase folders the name is
what tells a view from a table.

The objects are in layers of a DWH (`layers: {standard: recommended}` in
`modhouse.yaml`): `kafka_orders` is a source by its engine, `mv_raw_orders` writes the raw
layer, the folder of a file gives the layer of the others (`schema/raw/`, `schema/core/`
of shop, `schema/mart/` of reports). Rule `layer_order` checks that
nothing reads a later layer, and six model checks are on (`rules:`), by what the server
confirmed when `schema refresh` wrote `schema.lock`.

```text
modhouse.yaml                        connection, topology: cluster, vars, dump rules
modules/
  shop/
    schema/                         desired state, one object per file; core/ and raw/ give
                                    the layer, kafka/ is a folder for people (and a tag)
    schema.lock                     kind, file, order class, references, canonical DDL (generated)
    migrations/                     changes after the module was installed
    tests/contracts/                columns of v_orders_enriched are a contract (CSV)
    tests/scenarios/enrichment/     given/ (JSONL, SQL), expect/ (queries and CSV results)
    tests/migrations/20260115100000/  a test of the migration: old orders get status new
  reports/
    module.yaml                     depends_on: [shop], prefix: reports__
    schema/mart/                    the mart layer
    …
```

## Changing the schema

An engineer writes only the migration; `schema/` and `schema.lock` are regenerated.

```bash
f=modules/shop/migrations/$(date -u +%Y%m%d%H%M%S)_add_discount.sql
# write into $f:
#   ALTER TABLE raw_orders ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS discount Decimal(18, 2);
#   -- +modhouse down
#   ALTER TABLE raw_orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS discount;

modhouse install                                     # apply it locally
modhouse schema refresh --module shop --base-ref HEAD   # rewrite schema/ and schema.lock
modhouse check --base-ref HEAD                       # what CI runs: lint, a fresh install,
                                                    # test, base schema + new migrations ==
                                                    # new schema
modhouse rollback                                    # the Down section (allow_rollback: true)
```

The migrations in `modules/*/migrations/` were made this way. Together they are a
history of the shop, each a template of the
[migration playbook](../../docs/guides/MIGRATION_PLAYBOOK.md), which shows them as they
are:

| Migration | Template |
|---|---|
| `shop/…20260115100000_orders_status` | add a column, recreate the view that reads it |
| `reports/…20260120100000_daily_revenue_orders` | change the query of an MV (`MODIFY QUERY`, the dictionary qualified inside `ON CLUSTER` DDL) |
| `shop/…20260201100000_orders_amount_cents` | fill a new column (`MATERIALIZE COLUMN`), with a test of the migration |
| `shop/…20260205100000_orders_customer_index` | add and materialize a skip index |
| `shop/…20260210100000_v_orders_daily`, `…20260415100000_drop_v_orders_daily` | create a view, drop it |
| `shop/…20260215100000_orders_status_to_state` | rename a column, recreate the view |
| `shop/…20260301100000` to `…100300` | recreate `raw_orders` with another `ORDER BY`: pause the stream, copy, `EXCHANGE TABLES`, drop the old table, resume |
| `shop/…20260315100000_kafka_orders_skip_broken` | change a Kafka table (recreate it and its MV) |
| `reports/…20260320100000_customer_snapshots_hourly` | change the schedule of a refreshable view |
| `shop/…20260401100000_dict_customers_lifetime` | change a dictionary (`CREATE OR REPLACE`) |

Every one has Down: the CI of modhouse rolls the whole history back to the first
migration, installs it again and compares the database with a fresh install.

## What is in `schema/`

`schema refresh` writes changed objects as ClickHouse reports them (`SHOW CREATE`): quoted
columns, default `SETTINGS`, the query of a view reformatted, dictionary names
qualified with `${CH_DB}`; comments do not survive. Objects that did not change keep
their files as they are. Variables come back as placeholders whatever their values
(`TOPIC_PREFIX` may be empty); `dump` settings in `modhouse.yaml` cover the database name
inside literals (`database_var`) and the Keeper arguments of replicated tables
(`replicated_args`). The tables are written without them (`ENGINE = ReplicatedMergeTree`):
the server fills in its `default_replica_path` and `default_replica_name`, and `schema
refresh` keeps them left out after an `ALTER`.

## On a production cluster

Use the same modules with a configuration from the environment, e.g.

```yaml
connection:
  dsn: "${CLICKHOUSE_DSN}"
topology:
  mode: cluster
  cluster: "{cluster}"
state:
  insert_quorum: 2              # replicas that must confirm state writes
vars:
  CH_DB: "${CLICKHOUSE_DB}"
  CH_PASSWORD: "${CLICKHOUSE_PASSWORD}"
  KAFKA_BROKERS: "${KAFKA_BROKERS}"
  TOPIC_PREFIX: "${TOPIC_PREFIX}"
```

without `test_environment` and `allow_rollback`. The cluster needs the macros
`{cluster}` and `{replica}` that the SQL uses.
