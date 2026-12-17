# Configuration reference (`modhouse.yaml`)

Status: specification for v0.1.

The CLI reads this file (`--config`, default `modhouse.yaml`); the engine itself reads no
files and no environment.

---

## Location and precedence

- File: `--config PATH`, else `MODHOUSE_CONFIG`, else `./modhouse.yaml`. A missing
  `./modhouse.yaml` is not an error when everything required is given by flags/env (e.g.
  `--dsn`); a file named by `--config` or `MODHOUSE_CONFIG` must exist.
- A relative `modules_dir` in the file is relative to the directory of the file;
  `MODHOUSE_MODULES_DIR` is relative to the working directory. Its files are read inside
  the repository, the nearest folder above it with `.git` (`modules_dir` itself without
  one): a symlink is followed only there ([TESTS_FORMAT.md, "Consumer contracts"](TESTS_FORMAT.md#consumer-contracts)).
- Precedence per setting: **flags > `MODHOUSE_*` env > file > defaults.**
- Environment overrides supported by the CLI:

| Env | Setting |
|---|---|
| `MODHOUSE_CONFIG` | config file path |
| `MODHOUSE_DSN` | `connection.dsn` |
| `MODHOUSE_MODULES_DIR` | `modules_dir` |
| `MODHOUSE_BASE_REF` | `base_ref` |

Plus `MODHOUSE_LOG_LEVEL` / `MODHOUSE_LOG_FORMAT` for the global flags ([CLI.md](CLI.md)).

## Variable expansion

Every **string value** in the file supports `${VAR}` expanded from the process
environment when the file is loaded. Users choose their own env names.

- Syntax and escaping as in SQL files: `${NAME}` ([MODULE_FORMAT.md](MODULE_FORMAT.md#sql-file-processing)),
  `$${` → literal `${`. Use the names of the environment, `${CLICKHOUSE_DB}`; a key of
  `vars` may have dots, `shop.orders_queue.setting.kafka_topic_list: "${ORDERS_TOPIC}"`.
- Undefined env variable → error at load time.
- Expansion happens once, on load; it is separate from SQL variable substitution
  (`vars`, below).
- A value that becomes `true` / `false` or a number after expansion fills boolean and
  numeric settings, e.g. `allow_rollback: "${MODHOUSE_ALLOW_ROLLBACK}"`.

## Schema

```yaml
connection:              # required (or --dsn / MODHOUSE_DSN)
  dsn: string            # clickhouse-go DSN of the native protocol (clickhouse://host:9000,
                         # port 9440 with ?secure=true), may list several hosts; TLS etc.
                         # as DSN parameters. http:// and https:// are a config error
                         # before connecting, for every command, --dsn and MODHOUSE_DSN
                         # too: over HTTP the driver reports no failure of ON CLUSTER on
                         # another host, and a canceled query keeps running. The error
                         # of a DSN that is not a URL never repeats it (the password);
                         # TLS by ?secure=true, a self-signed certificate by &skip_verify=true
  password: string       # the password of a DSN that has none (one a URL would have to
                         # escape); a DSN with a password, an empty one too, keeps it
  settings: {string: string}   # ClickHouse settings of every query of modhouse: the
                               # session, state writes, state DDL and every statement of
                               # user SQL (e.g. distributed_ddl_task_timeout); the output
                               # mode is fixed to 'throw' on a cluster, 'throw_only_active'
                               # in replicated mode (STATE_TABLES.md, partial failure);
                               # alter_sync defaults to 2 on a cluster (every replica) and
                               # database_atomic_wait_for_drop_and_detach_synchronously to 1
                               # (MODULE_FORMAT.md); log_comment is reserved (it marks
                               # modhouse's statements)
  dial_timeout: duration # default 5s; connect + ping
  http_url: string       # optional; HTTP endpoint of the scenarios (TESTS_FORMAT.md);
                         # uses the same user / password (basic auth) and database as above

topology:
  mode: single | cluster | replicated # default: single; replicated: a database with
                         # engine Replicated (below)
  cluster: string        # required for cluster and replicated; usually "{cluster}"
  ddl_queue_path: string # Keeper path of the distributed DDL queue (distributed_ddl.path
                         # of the server), read for unfinished DDL of the database
                         # (STATE_TABLES.md); default /clickhouse/task_queue/ddl; not
                         # read in replicated mode

state:                   # the state tables modhouse_versions and modhouse_lock (STATE_TABLES.md)
  engine: string         # engine of the versions table; defaults below
  insert_quorum: int     # for state writes (cluster); default: the replicas of the
                         # versions table (system.replicas), a majority of them in
                         # replicated mode; 0 turns it off

modules_dir: string      # default "modules"

base_ref: string         # optional, no default; the git ref of the base revision when
                         # lint, check, check consistency or schema refresh get no
                         # --base-ref, e.g. main (CLI.md, "Base revision")

naming:                  # optional; rule naming: patterns (path.Match) of the names, checked
                         # after the module prefix; an empty pattern drops one of the standard
  standard: string       # built-in set: recommended (view v_*,
                         # mv mv_*, rmv rmv_*, dict dict_*, raw raw_*, stream {engine}_*);
                         # default: none
  kinds:                 # table, view, mv, rmv, dict, function, other
    <kind>: string
  roles:                 # stream: a table of a streaming engine (graph.streaming_engines and
    <role>: string       # the defaults), {engine} in its pattern is the engine in lower case
                         # (allowed there only); raw: the TO target of an MV that fires on a stream
  engines:               # engine name pattern (path.Match), e.g. Kafka, RabbitMQ, Distributed;
    <engine>: string     # of several matching an engine the longest applies

layers:                  # optional; rule layer_order and the model checks (nothing without it)
  standard: string       # built-in set: recommended (source, raw, staging, core, mart; prefixes
                         # raw_, stg_, fct_ / dim_, mart_; public mart)
  order: [string]        # the layers, data flowing from the first to the last; replaces the
                         # standard's; each a name a folder of schema/ can have
  prefixes:              # per layer: name prefixes, read after the module prefix and the
    <layer>: [string]    # literal prefix of the kind's naming pattern (v_stg_orders: stg_)
  reads:                 # per layer: the layers its objects may read; default: its own and
    <layer>: [string]    # every earlier one
  require: bool          # default false; true: an object without a layer is a violation
  public: [string]       # layers read from outside (public_contract, public_documented,
                         # public_tested; unread_objects skips them)
  other_databases:       # objects of other databases (path.Match on db.name) → layer;
    <pattern>: string    # default: the first layer

rules:                   # optional; per rule: its level, and its parameters if it has some
  <rule_name>: error|warning|disabled   # short form: only the level
  <rule_name>:                          # full form: the level next to the parameters
    level: error|warning|disabled       # default: the default level of the rule
    # rule-specific params: naming and the model checks have some (below); any other
    # key is an error; e.g.:
  single_writer:
    level: warning
    scope: raw

allow_rollback: bool     # default false; enables `rollback` / `reapply` (v0.1).
                         # Typically from env per environment, e.g. "${MODHOUSE_ALLOW_ROLLBACK}";
                         # the consuming project decides per environment.

test_environment: bool   # default false; marks a disposable environment where modhouse may
                         # truncate module tables, load data (`test` scenarios) and
                         # create scratch databases (`check consistency`,
                         # `schema refresh`).
                         # Typically "${MODHOUSE_TEST_ENVIRONMENT}": true in CI / local only.
                         # Read-only checks (`test --no-scenarios`, `verify`) need no flag.

vars:                    # values for ${NAME} in SQL files
  NAME: string

install:
  parallel: int          # default 4; how many schema objects of one level of the
                         # dependency graph a fresh or scratch install creates at a time,
                         # each on its own connection (DESIGN.md, "Order"); 1 creates them
                         # one by one. Migrations always run one by one.

adopt:
  preconditions:
    - name: string
      query: string      # must return a single true/1 value, otherwise adopt fails
                         # (CLI.md, "adopt"); e.g. the previous migrator reached the baseline

dump:
  database_var: string   # optional, e.g. CLICKHOUSE_DB; replaces the database name inside
                         # string literals (dictionary DB '...', qualified names in queries)
  replicated_args: string  # optional; path and replica arguments of replicated engines
                           # in dump (schema refresh: as the defining statement wrote them):
                           # "omit" leaves out those equal to default_replica_path /
                           # default_replica_name; a template replaces them, e.g.
                           # "'/clickhouse/tables/{uuid}/{shard}', '{replica}'";
                           # default: omit in replicated topology; otherwise as reported,
                           # database name in the path → {database}
  exclude: [string]      # optional; names or path.Match patterns of objects of another
                         # tool (the journal of an external migrator, goose_db_version):
                         # schema dump does not write them, diff does not compare them on
                         # either side, schema install does not count them as foreign.
                         # Refused: "*", a bad pattern. A dump of a module with migrations
                         # that would exclude one, or of an object that references one,
                         # is refused (dump_refused).

  initial_data: [string] # optional; exact names of small independent MergeTree tables
                         # (single) or ReplicatedMergeTree tables (one replication group
                         # across all nodes; one shard for Replicated databases);
                         # capture rows in initial_data/ alongside normal schema DDL;
                         # external-migrator workflow only; no overlap with exclude,
                         # no wildcards or partial dumps.

graph:                   # the object graph of schema refresh (DESIGN.md, "Order")
  passive_engines: [string]    # added to the default list: engines (path.Match patterns)
                               # that receive data only through INSERT; any other engine
                               # is an initiator. Default: *MergeTree, Log, TinyLog,
                               # StripeLog, Memory, Null, Set, Join, Buffer, Distributed,
                               # KeeperMap, EmbeddedRocksDB, Merge, Dictionary,
                               # GenerateRandom, URL, S3, File, MySQL, PostgreSQL, MongoDB,
                               # Redis, SQLite, AzureBlobStorage, HDFS, JDBC, ODBC, Hive,
                               # Iceberg*, DeltaLake*, Hudi and the streaming engines
  streaming_engines: [string]  # added to the default list: lazy streaming engines (read
                               # only once an MV is attached; the MV is an initiator).
                               # Default: Kafka, RabbitMQ, NATS, FileLog, S3Queue, AzureQueue

lock:                    # v0.1
  enabled: bool          # default true: KeeperMap on a cluster, generations of a
                         # table on a single server (STATE_TABLES.md)
  ttl: duration          # default 2m; a lock without heartbeat for ttl may be taken
                         # over (heartbeat every ttl/3, whatever a statement lasts)
  timeout: duration      # default 5m; how long to wait for a held lock; above ttl, a
                         # run waiting for the lock of a run that died takes it over
  keeper_path_prefix: string   # KeeperMap root of a cluster; default "/modhouse"

x-<anything>: any        # ignored by modhouse
```

Unknown top-level keys that do not start with `x-` → error.

`connection.http_url`: use the final endpoint, since the client refuses redirects. The
scenarios run over the HTTP interface (the server prints the
text of a result, and a data file is the body of a request); it is required only when
selected modules have scenarios and `--no-scenarios` is not given, and `modhouse test`
and `check` stop before any test without it (`config_invalid`). It authenticates with
the user and password of the connection (basic auth) and queries the database the tests
run in, with the settings of [TESTS_FORMAT.md](TESTS_FORMAT.md) ("Output"). `install` and the deployment never
use it.

### Defaults for `state.engine`

| Mode | Default |
|---|---|
| single | `MergeTree` |
| cluster | `ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')` |

`{table}` is substituted by the tool with the state table name; other macros are left to
ClickHouse. State tables are never recreated, so a path by name is safe for them; for
project tables that a migration may recreate, `{uuid}` is the safer path
([migration playbook](../guides/MIGRATION_PLAYBOOK.md#recreate-a-table)).

### Rules

`rules:` sets the level of a rule (`error`, `warning`, `disabled`) and its parameters, as
`<rule>: <level>` or `<rule>: {level: <level>, <parameter>: …}`; a value may come from the
environment. Every check, its default level, what it checks, its parameters and its
exceptions are listed in [RULES.md](RULES.md). A name that is not a rule, a project error
named here (it has no level), a level other than the three, and a key other than `level`
and the rule's parameters are config errors; `enabled` is refused with the hint to use
`level`. modhouse.yaml names no object and no module: what is special about an object is
said by its module (`objects` of `module.yaml`).

**Layers** (`layers`, docs/research/DWH_LAYERS.md). The layer of an object comes from
what the server told `schema refresh` (`schema.lock`) and from its **hint**: the layer
prefix of its name, read after the module prefix and the literal prefix of its kind's
naming pattern (`v_stg_orders` → `stg_`, `mv_raw_orders` → `raw_`), else a folder of
its schema file named like a layer (`schema/core/…`, `schema/core/orders/…`):

1. its **role**: a **source** — a table of a streaming engine (the defaults and
   `graph.streaming_engines`) or of an integration engine (MySQL, PostgreSQL, MongoDB,
   Redis, SQLite, JDBC, ODBC, S3, URL, File, HDFS, AzureBlobStorage, GCS, Hive, Hudi,
   Iceberg*, DeltaLake*, …) that no view writes into, or a dictionary without a `source`
   reference into the database — takes the layer of its hint, else the first layer; a
   **sink** (such a table a view writes into: a Kafka producer, an export to S3) and a
   **pass-through** (`Null`, `Buffer`) take the layer of their hint, else of their
   writer's hint; such a table written by a view whose target the
   server did not confirm (before ClickHouse 26.8, a source the probe cannot insert into)
   is laid out the same way, and the checks of streams skip it with a note;
2. a materialized view or RMV: the layer of its confirmed `TO` target (the view is the
   arrow into it), its own when the target is a sink or a pass-through or not confirmed;
3. otherwise: the layer of its hint, else none.

A hint that says another layer than the object gets — a name prefix and a folder that
disagree, a view whose prefix or folder is not the layer of its target — and a layer
folder inside another are violations of `layer_order`: the name and the place promise a
layer, the rule holds them to it. A file `schema refresh` writes for a new object goes
to the root of `schema/`; one without a layer prefix gets its layer when it is moved
into the folder of one.

`layer_order` (disabled by default, nothing without `layers`): an object reads only the layers
`reads` allows its own — by default its own and every earlier one in `order`. Its reads
are the references of `schema.lock` the server confirmed of kind `ref`, `fires_on`,
`dict`, `join_get`, `source`, `depends_on`, a table function (`table_functions`; the
first layer) and an object of another database (`other_databases`); a reference to its own `TO`
target is not a read (an incremental view reads what it wrote). References the server
did not confirm are skipped and named in a note of `lint`. An object without a layer
is not checked, or a violation with `require: true`.

**Model checks** (`aggregate_target`, `stream_consumed`, `single_writer`, `unread_objects`,
`stream_errors`, `public_documented`, `public_tested`, `public_contract`): built in,
disabled by default, each turned on with a level; they read `schema.lock` and the
configuration. What each checks and its parameters: [RULES.md](RULES.md#the-data-model).

### Module selection

Commands taking modules accept `--module a,b`. Without it,
`install`/`plan`/`verify`/`test` use all modules. Dependencies of selected modules are
always included.

---

## Example: single node

```yaml
connection:
  dsn: "clickhouse://${CH_USER}:${CH_PASSWORD}@localhost:9000/analytics"

topology:
  mode: single

modules_dir: modules

vars:
  RABBIT_HOST: "${RABBIT_HOST}"
```

## Example: cluster

```yaml
connection:
  dsn: "clickhouse://${CH_USER}@ch-1:9440,ch-2:9440/dwh?secure=true"
  password: "${CH_PASSWORD}"
  http_url: "https://ch-1:8443"

topology:
  mode: cluster
  cluster: "{cluster}"

state:
  insert_quorum: 2

vars:
  KAFKA_BROKER_LIST: "${KAFKA_BROKER_LIST}"

lock:
  timeout: 45m             # above the longest migration: containers that install on start wait
```

## Replicated mode

`mode: replicated` is for a database with engine `Replicated`: the log of the database
applies every DDL statement on every replica, in its order, also on a replica that
was down when it returns. Preflight refuses this mode on a database of another engine,
and the other modes on a `Replicated` database.

- **No `ON CLUSTER`.** The database refuses it (code 80): the rule `on_cluster` reports
  every statement that has it, and ModHouse sends none. A `Replicated*MergeTree` is
  written without Keeper arguments, the database chooses the path; preflight refuses
  arguments while `database_replicated_allow_replicated_engine_arguments` is 0.
- **Every object on every replica.** No placement applies: a refreshable view is
  not placed on one replica, and `replicas: one` or `one_per_shard` in `objects` of a
  module is a violation of `module_objects`. An `APPEND` refreshable view refreshes once per shard; one without `APPEND` is
  refused by preflight in a database of more than one shard (every shard exchanges the
  target through the log of the whole database, and the rows are lost).
- **One journal for every shard.** The state tables keep the Keeper path of
  `state.engine` (`database_replicated_allow_replicated_engine_arguments = 1` for their
  DDL only): the path the database chooses is one per shard.
- **An inactive replica is not waited for.** Distributed DDL runs with
  `distributed_ddl_output_mode = 'throw_only_active'`; unfinished DDL is an active
  replica behind the log of the database (`ddl_pending` after `lock.timeout`), an
  inactive one is the warning `replica_inactive`; reads of every replica (`verify`,
  preflight) skip an unreachable one.
- `cluster` names the cluster of `remote_servers` over the replicas, read by `verify`
  and used for `CREATE DATABASE` of the scratch databases (their engine copies the
  database's, with a Keeper path next to its path).
- Tables of an engine that does not replicate (`MergeTree`) are created on every
  replica, each with its own data: the warning `engine_not_replicated`.
- Refreshable views need the Keeper feature flag `create_if_not_exists` (not on by
  default in the Keeper of 25.x): preflight refuses them without it.

```yaml
topology:
  mode: replicated
  cluster: "{cluster}"
```

## Example: Kafka ingestion on a cluster

A folder tag, environment-specific values as variables, and dump rules that keep
`schema/` and `schema.lock` independent of the environment.

```yaml
connection:
  dsn: "clickhouse://${CLICKHOUSE_USER}@${CLICKHOUSE_HOST}:${CLICKHOUSE_PORT}/${CLICKHOUSE_DB}"
  password: "${CLICKHOUSE_PASSWORD}"

topology:
  mode: cluster
  cluster: "{cluster}"

state:
  insert_quorum: 2

# Kafka tables are tagged external by their engine, the MVs over and into them through
# their references; the URL tables in schema/partners/ of a module are tagged partners
# by their folder: --skip-tag partners leaves them out.

vars:
  KAFKA_BROKER_LIST: "${KAFKA_BROKER_LIST}"
  KAFKA_TOPIC_PREFIX: "${KAFKA_TOPIC_PREFIX}"
  KAFKA_GROUP_PREFIX: "${KAFKA_GROUP_PREFIX}"
  KAFKA_NUM_CONSUMERS: "${KAFKA_NUM_CONSUMERS}"
  CLICKHOUSE_DB: "${CLICKHOUSE_DB}"             # dictionary sources, qualified names
  CLICKHOUSE_USER: "${CLICKHOUSE_USER}"
  CLICKHOUSE_PASSWORD: "${CLICKHOUSE_PASSWORD}"

dump:
  database_var: CLICKHOUSE_DB
  replicated_args: omit

adopt:
  preconditions:
    - name: previous migrator reached the freeze version
      query: "SELECT max(version) >= '20260301000000' FROM schema_migrations"
```

Note: an env variable that is legitimately empty (e.g. `KAFKA_GROUP_PREFIX=`) is
defined and expands to an empty string; only unset variables are errors.
