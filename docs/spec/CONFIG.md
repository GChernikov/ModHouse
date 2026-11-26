# Configuration (`modhouse.yaml`)

Status: specification for v0.1, unless marked v0.2.

The CLI reads this file (`--config`, default `modhouse.yaml`); the engine itself reads no
files and no environment.

---

## Location and precedence

- File: `--config PATH`, else `MODHOUSE_CONFIG`, else `./modhouse.yaml`. A missing
  `./modhouse.yaml` is not an error when everything required is given by flags/env (e.g.
  `--dsn`); a file named by `--config` or `MODHOUSE_CONFIG` must exist.
- A relative `modules_dir` in the file is relative to the directory of the file;
  `MODHOUSE_MODULES_DIR` is relative to the working directory.
- Precedence per setting: **flags > `MODHOUSE_*` env > file > defaults.**
- Environment overrides supported by the CLI:

| Env | Setting |
|---|---|
| `MODHOUSE_CONFIG` | config file path |
| `MODHOUSE_DSN` | `connection.dsn` |
| `MODHOUSE_MODULES_DIR` | `modules_dir` |

Plus `MODHOUSE_LOG_LEVEL` / `MODHOUSE_LOG_FORMAT` for the global flags (CLI.md).

## Variable expansion

Every **string value** in the file supports `${VAR}` expanded from the process
environment when the file is loaded. Users choose their own env names.

- Syntax and escaping as in SQL files: `${NAME}`, `NAME` = `^[A-Z][A-Z0-9_]*$`,
  `$${` → literal `${`.
- Undefined env variable → error at load time.
- Expansion happens once, on load; it is separate from SQL variable substitution
  (`vars`, below).
- Exception: `dump.replace[].replacement` is not expanded; its `${VAR}` are the SQL
  placeholders that `schema dump` writes.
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
                         # of a DSN that is not a URL never repeats it (the password)
  # or, instead of dsn (the keys below apply only with hosts):
  hosts: [string]        # host:port
  database: string
  user: string
  password: string
  secure: bool           # TLS, default false
  tls_skip_verify: bool  # default false
  settings: {string: string}   # ClickHouse settings for the session
  dial_timeout: duration # default 5s; connect + ping
  http_url: string       # optional; HTTP endpoint of the scenarios (TESTS_FORMAT.md);
                         # uses the same user / password (basic auth) and database as above

topology:
  mode: single | cluster | replicated # default: single; replicated: a database with
                         # engine Replicated (below)
  cluster: string        # required for cluster and replicated; usually "{cluster}"
  state_engine: string   # engine for state tables; defaults below
  insert_quorum: int     # for state writes (cluster); default: the replicas of the
                         # versions table (system.replicas), a majority of them in
                         # replicated mode; 0 turns it off
  ddl_queue_path: string # Keeper path of the distributed DDL queue (distributed_ddl.path
                         # of the server), read for unfinished DDL of the database
                         # (STATE_TABLES.md); default /clickhouse/task_queue/ddl; not
                         # read in replicated mode
  settings: {string: string}   # per-query settings for state writes, state DDL and every
                               # statement of user SQL (e.g. distributed_ddl_task_timeout);
                               # the output mode is fixed to 'throw' on a cluster,
                               # 'throw_only_active' in replicated mode
                               # (STATE_TABLES.md, partial failure); alter_sync
                               # defaults to 2 on a cluster (every replica) and
                               # database_atomic_wait_for_drop_and_detach_synchronously
                               # to 1 (MODULE_FORMAT.md); log_comment
                               # is reserved (it marks modhouse's statements)

state:
  versions_table: string     # default modhouse_versions
  lock_table: string         # default modhouse_lock

modules_dir: string      # default "modules"

policies:                # optional; added after the defaults of MODULE_FORMAT.md
  - match:               # an empty list matches everything
      kind: [string]     # table, view, mv, rmv, dict, function, other
      engine: [string]   # engine name patterns (path.Match), e.g. "*MergeTree"
    tags: [string]       # for --skip-tag; propagate to what references the object
    allow: [string]      # rules not checked on the object's file (not project errors)
    replicas: all | one | one_per_shard  # where the object exists in cluster topology;
                         # one: one copy in the cluster; last match wins; only all
                         # in replicated mode

groups:                  # optional; tags of the objects of a folder of schema/
  <path>:                # relative to schema/ of every module, subfolders included
    tags: [string]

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
                         # standard's
  prefixes:              # per layer: name prefixes, read after the module prefix and the
    <layer>: [string]    # literal prefix of the kind's naming pattern (v_stg_orders: stg_)
  reads:                 # per layer: the layers its objects may read; default: its own and
    <layer>: [string]    # every earlier one
  require: bool          # default false; true: an object without a layer is a violation
  public: [string]       # layers read from outside (public_contract, public_documented,
                         # public_tested; unread_objects skips them)
  external:              # objects of other databases (path.Match on db.name) → layer;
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

module_sets:             # v0.2; an error when set in v0.1 (--module list, may be built from env)
  <set_name>: [module]

allow_rollback: bool     # default false; enables `rollback` / `reapply` (v0.1).
                         # Typically from env per environment, e.g. "${MODHOUSE_ALLOW_ROLLBACK}";
                         # the consuming project decides per environment.

test_environment: bool   # default false; marks a disposable environment where modhouse may
                         # truncate module tables, load data (`test` scenarios) and
                         # create scratch databases (`check consistency`,
                         # `schema refresh`, `verify --ddl` in v0.2).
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
  auto: bool             # default false; `install` adopts automatically when state tables
                         # are missing but the schema exists (v0.1)
  preconditions:
    - name: string
      query: string      # must return a single true/1 value, otherwise adopt fails
  previous: string       # query returning one column of strings: the names of the
                         # migrations a migrator used before modhouse applied, matched with
                         # the aliases of the migrations (MODULE_FORMAT.md, "Aliases";
                         # CLI.md, "adopt")

verify:
  ignore: [string]       # glob patterns of objects never reported as extra (v0.2; an
                         # error when set in v0.1)

dump:
  replace:               # deprecated; project-specific rewrites of `schema dump` of a live
                         # database, applied in order after built-ins and to the DDL of
                         # schema.lock (MODULE_FORMAT.md); schema refresh ignores them:
                         # placeholders come from the statements that defined the objects
                         # (CLI.md, "schema refresh")
    - pattern: string    # Go regular expression
      replacement: string  # may contain ${VAR} and $1-style groups
  database_var: string   # optional, e.g. CLICKHOUSE_DB; replaces the database name inside
                         # string literals (dictionary DB '...', qualified names in queries)
  # vars: removed (an error): schema refresh keeps unchanged files verbatim and takes
  # changed objects from the statements that defined them, whatever the values are
  replicated_args: string  # optional; path and replica arguments of replicated engines
                           # in dump (schema refresh: as the defining statement wrote them):
                           # "omit" leaves out those equal to default_replica_path /
                           # default_replica_name; a template replaces them, e.g.
                           # "'/clickhouse/tables/{uuid}/{shard}', '{replica}'";
                           # default: as reported, database name in the path → {database}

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
  opaque: [string]       # objects whose references schema refresh cannot see (computed
                         # dictionary name, Merge, remote()): not refused, initiators

lock:                    # v0.1
  enabled: auto|bool     # default auto: on for cluster topology, off for single
  ttl: duration          # default 2m; a lock without heartbeat for ttl may be taken
                         # over (heartbeat every ttl/3, whatever a statement lasts)
  timeout: duration      # default 5m; how long to wait for a held lock; above ttl, a
                         # run waiting for the lock of a run that died takes it over
  keeper_path_prefix: string   # KeeperMap root; default "/modhouse"

x-<anything>: any        # ignored by modhouse
```

Unknown top-level keys that do not start with `x-` → error.

`connection.http_url`: the scenarios run over the HTTP interface (the server prints the
text of a result, and a data file is the body of a request); it is required only when
selected modules have scenarios and `--no-scenarios` is not given, and `modhouse test`
and `check` stop before any test without it (`config_invalid`). It authenticates with
the user and password of the connection (basic auth) and queries the database the tests
run in, with the settings of TESTS_FORMAT.md ("Output"). `install` and the deploy never
use it.

### Defaults for `topology.state_engine`

| Mode | Default |
|---|---|
| single | `MergeTree` |
| cluster | `ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')` |

`{table}` is substituted by the tool with the state table name; other macros are left to
ClickHouse. State tables are never recreated, so a path by name is safe for them; for
project tables that a migration may recreate, `{uuid}` is the safer path
([migration playbook](../guides/MIGRATION_PLAYBOOK.md#recreate-a-table)).

### Rules

Two kinds of checks (docs/DESIGN.md, "Validation rules"):

- **Project errors**: what is certain to fail or to give a wrong result. They have no
  settings: `lint`, `check`, `plan`, `install`, `adopt` and `reapply` stop on one
  before any change, and naming one under `rules:` is a config error. Only the selected
  modules and their dependencies are checked. They are `section_markers`,
  `unclosed_quote_or_comment`, `module_graph`, `schema_lock`, `migration_names`,
  `unique_versions`, `migration_aliases`, `file_object_name`, `module_prefix`,
  `variables`, `unique_object_names` and `no_set` (MODULE_FORMAT.md).
- **Rules**: everything else. Each has one setting, its `level`: `error` fails
  `lint` and `check` (exit 2), `warning` is reported and does not fail them,
  `disabled` turns it off (not `off`: YAML 1.1 tools read it as `false`). Rules never
  run in `install` or another command that changes the database, so they never stop a
  deploy.

| Default level | Rules |
|---|---|
| `error` | `migration_order`, `schema_lock_current`, `destructive_change`, `module_visibility`, `no_foreign_writes`, `on_cluster`, `idempotent_ddl`, `test_layout`, `hidden_secret`, `alter_of_templated_object`, `rename_of_view_source`, `mv_on_replace_rmv`, `module_dependencies` |
| `warning` | `non_idempotent_statement`, `materialize_after_add`, `one_view_per_stream`, `file_encoding`, `empty_migration`, `duplicate_stream_group`, `dict_query_qualified`, `down_roundtrip` |
| `disabled` | the data model, turned on by a project: `naming`, `layer_order` and the model checks (below) |

`on_cluster` is active only in cluster topology. `migration_order`,
`alter_of_templated_object`, `rename_of_view_source` and `materialize_after_add` run only
with `lint --base-ref` (and `modhouse check`). `naming` checks nothing without
`naming` patterns, except its parameter `forbidden`: no name, after the module prefix,
matches a pattern of a leftover (path.Match; default `tmp_*`, `bak_*`, `*_old`,
`*_copy`, `*_bak`, `*_tmp`; schema files only, a migration may use such names on the
way). `one_view_per_stream` reads the `fires_on` edges of `schema.lock`
(nothing for a module without one). `module_dependencies` is run by `modhouse test`;
`disabled` drops its cases, `warning` reports them as `WARN` without failing.
`public_contract` and `down_roundtrip` of level `warning` list their findings as
warnings of `check consistency`, and the module stays consistent. `destructive_change` runs only with
`lint --base-ref` (and `modhouse check`). A rule name that is not built in,
a level other than the three and a key other than `level` and the rule's parameters are
config errors; `enabled` is refused with the hint to use `level`. A rule is not
checked where an exception says so: `allow` of a policy for a kind of object, or
`-- +modhouse allow <rule>: <reason>` on a statement of a migration (MODULE_FORMAT.md,
"Exceptions"); a rule name there that does not exist, or a project error, is an error.

**Layers** (`layers`, docs/research/DWH_LAYERS.md). The layer of an object comes from
what the server told `schema refresh` (`schema.lock`) and from its name:

1. its **role**: a **source** — a table of a streaming engine (the defaults and
   `graph.streaming_engines`) or of an integration engine (MySQL, PostgreSQL, MongoDB,
   Redis, SQLite, JDBC, ODBC, S3, URL, File, HDFS, AzureBlobStorage, GCS, Hive, Hudi,
   Iceberg*, DeltaLake*, …) that no view writes into, or a dictionary without a `source`
   reference into the database — takes the layer of its layer prefix, else the first
   layer; a **sink** (such a table a view writes into: a Kafka producer, an export to S3)
   and a **pass-through** (`Null`, `Buffer`) take the layer of their prefix, else of their
   writer's name, else of their module; such a table written by a view whose target the
   server did not confirm (before ClickHouse 26.8, a source the probe cannot insert into)
   is laid out the same way, and the checks of streams skip it with a note;
2. a materialized view or RMV: the layer of its confirmed `TO` target (the view is the
   arrow into it), its own when the target is a sink or a pass-through or not confirmed;
3. otherwise: the layer of its layer prefix, read after the module prefix and the
   literal prefix of its kind's naming pattern (`v_stg_orders` → `stg_`, `mv_raw_orders`
   → `raw_`), else the layer of its module (`module.yaml` `layer`), else none.

`layer_order` (disabled by default, nothing without `layers`): an object reads only the layers
`reads` allows its own — by default its own and every earlier one in `order`. Its reads
are the references of `schema.lock` the server confirmed of kind `ref`, `fires_on`,
`dict`, `join_get`, `source`, `depends_on`, a table function (`table_functions`; the
first layer) and an object of another database (`external`); a reference to its own `TO`
target is not a read (an incremental view reads what it wrote). References the server
did not confirm are skipped and named in a note of `lint`. An object without a layer
is not checked, or a violation with `require: true`.

**Model checks** — built in, disabled by default, each turned on with a level (a value
may come from env: `aggregate_target: "${MODHOUSE_MODEL_CHECKS}"`). They read `schema.lock`
(modules without one are not checked) and the configuration:

| Rule | Checks | Parameters (default) |
|---|---|---|
| `aggregate_target` | an MV whose outer query aggregates (`aggregates` of the lock) writes into an aggregating engine, or into a `*ReplacingMergeTree` when it only picks rows (`picks_rows`: the latest state per key, deduplication); RMVs, sinks, pass-throughs and Distributed targets are not checked | `engines`: added to `*AggregatingMergeTree`, `*SummingMergeTree` |
| `stream_consumed` | a stream that is a source is read by a materialized view | — |
| `single_writer` | a table (not a sink or pass-through) is the target of at most one view; a deliberate union is allowed by a policy. With `scope: raw` only a raw table: written by a view over a stream, it is written by no other view | `scope`: `all` or `raw` (`all`) |
| `unread_objects` | a table or dictionary of a layer before the last and not public, not a source, sink or pass-through, is read by something of the project (a confirmed reference; the destination of a `Distributed` or `Buffer` table is read through it); needs a lock in every module | `external`: name patterns read from outside (the application) |
| `stream_errors` | a stream that is a source sets its error mode (`kafka_handle_error_mode`, `rabbitmq_handle_error_mode`, `nats_handle_error_mode`, `handle_error_mode` of FileLog) to anything but `default`, or a number of broken messages to skip (`kafka_skip_broken_messages`, `rabbitmq_skip_broken_messages`, `nats_skip_broken_messages`) other than 0; in mode `stream` a bad message reaches every view as a row of defaults with the error in `_error`, so each view of the stream reads `_error` (e.g. `WHERE _error = ''`) | `engines` (`Kafka`, `RabbitMQ`, `NATS`, `FileLog`) |
| `public_documented` | a table, view or dictionary of a public layer has a `COMMENT`, and each of its columns too | `columns` (`true`) |
| `public_tested` | a table, view or dictionary of a public layer has a contract (`tests/contracts/<object>.csv`) | — |
| `public_contract` | `modhouse check` (`check consistency`): a public object keeps its columns — none dropped or renamed, no type changed except to `Nullable(T)`, to or from `LowCardinality(T)` or a change in `allow` — and is not dropped, unless a migration added since the base marks it: `-- +modhouse breaking <object>[, <object>…]: <reason>`; read from `system.columns` of the base, installed before the migrations, and of the fresh install | `allow`: `"<from> -> <to>"` type patterns (path.Match), e.g. `"UInt32 -> UInt64"` |

### Module selection

Commands taking modules accept `--module a,b` or (v0.2) `--module-set NAME`. Without either,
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
  hosts: ["ch-1:9000", "ch-2:9000"]
  database: dwh
  user: "${CH_USER}"
  password: "${CH_PASSWORD}"
  secure: true
  http_url: "https://ch-1:8443"

topology:
  mode: cluster
  cluster: "{cluster}"
  insert_quorum: 2

vars:
  KAFKA_BROKER_LIST: "${KAFKA_BROKER_LIST}"

lock:
  enabled: auto
  timeout: 45m             # above the longest migration: containers that install on start wait
```

## Replicated mode

`mode: replicated` is for a database with engine `Replicated`: the log of the database
applies every DDL statement on every replica, in its order, also on a replica that
was down when it returns. Preflight refuses this mode on a database of another engine,
and the other modes on a `Replicated` database.

- **No `ON CLUSTER`.** The database refuses it (code 80): the rule `on_cluster` reports
  every statement that has it, and modhouse sends none. A `Replicated*MergeTree` is
  written without Keeper arguments, the database chooses the path; preflight refuses
  arguments while `database_replicated_allow_replicated_engine_arguments` is 0.
- **Every object on every replica.** No placement applies: the default policy of
  refreshable views places nothing, and `replicas: one` or `one_per_shard` is a config
  error. An `APPEND` refreshable view refreshes once per shard; one without `APPEND` is
  refused by preflight in a database of more than one shard (every shard exchanges the
  target through the log of the whole database, and the rows are lost).
- **One journal for every shard.** The state tables keep the Keeper path of
  `state_engine` (`database_replicated_allow_replicated_engine_arguments = 1` for their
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
  hosts: ["${CLICKHOUSE_HOST}:${CLICKHOUSE_PORT}"]
  database: "${CLICKHOUSE_DB}"
  user: "${CLICKHOUSE_USER}"
  password: "${CLICKHOUSE_PASSWORD}"

topology:
  mode: cluster
  cluster: "{cluster}"
  insert_quorum: 2

# Kafka tables are tagged external by the default policy, the MVs over and into them
# through their references; the URL tables of partners/ are tagged too.
groups:
  partners: {tags: [external]}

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
  auto: true
  preconditions:
    - name: previous migrator reached the freeze version
      query: "SELECT max(version) >= '20260301000000' FROM schema_migrations"
```

Without a freeze, when the previous migrator keeps getting migrations until each
environment switches: every one of its migrations is a migration of modhouse with its
name as alias, and `previous` lists what it applied:

```yaml
adopt:
  auto: true
  previous: "SELECT version FROM schema_migrations"
```

Note: an env variable that is legitimately empty (e.g. `KAFKA_GROUP_PREFIX=`) is
defined and expands to an empty string; only unset variables are errors.
