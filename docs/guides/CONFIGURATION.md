# Configuring a project

How to set up `modhouse.yaml` for a single node, for a cluster and for the environments of a
project. Every key is listed in the reference, [spec/CONFIG.md](../spec/CONFIG.md).

---

## A minimal project

```text
modhouse.yaml
modules/
  core/
    schema/events.sql
    schema.lock          # written by `modhouse schema refresh`
```

```yaml
# modhouse.yaml
connection:
  dsn: "clickhouse://default:@localhost:9000/default"   # user:password@host:port/database
```

That is enough for a single node: topology `single`, modules in `modules/`, default
rules. `modhouse lint` does not connect to ClickHouse.

ModHouse looks for the file in `--config`, then `MODHOUSE_CONFIG`, then
`./modhouse.yaml`. `modules_dir` is relative to the file. The environment variables
`MODHOUSE_DSN`, `MODHOUSE_MODULES_DIR` (relative to the working directory),
`MODHOUSE_LOG_LEVEL` and `MODHOUSE_LOG_FORMAT` override the file; the flags `--dsn`,
`--log-level` and `--log-format` override both.

## Values from the environment

There are two kinds of placeholders, and they are resolved at different times:

| Where | Syntax | Resolved |
|---|---|---|
| any string in `modhouse.yaml` | `${ENV_NAME}` | from the process environment when the file is loaded (by every command, also `lint`); an unset variable is an error, an empty one is fine for strings but not for booleans and numbers |
| SQL files | `${NAME}` | from `vars` in `modhouse.yaml` when a statement is executed; `lint` reports names missing from `vars` |

The usual pattern is to keep one file for all environments and pass the
differences through env variables:

```yaml
connection:
  dsn: "${CLICKHOUSE_DSN}"
vars:
  CH_DB: "${CLICKHOUSE_DB}"
  KAFKA_BROKERS: "${KAFKA_BROKERS}"
allow_rollback: "${MODHOUSE_ALLOW_ROLLBACK}"       # "true" in development, "false" in production
test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"   # "true" only in CI and locally
```

Write `$${` for a literal `${`. Secrets belong in the environment, not in the file.

## Connection

A DSN, and the password apart when it is easier than escaping it in a URL:

```yaml
connection:
  dsn: "clickhouse://${CH_USER}@ch-1:9440,ch-2:9440/dwh?secure=true"   # &skip_verify=true: a self-signed certificate
  password: "${CH_PASSWORD}"
```

The DSN uses the native protocol, port 9000 (9440 with TLS). `http://` and `https://` are
refused before connecting: over HTTP the driver does not see a failure of `ON CLUSTER` on
another host, so a failed migration could be recorded as executed.

`password` fills in the password of a DSN that has none, wherever the DSN comes from
(`--dsn`, `MODHOUSE_DSN` or the file); a DSN with a password keeps it. `settings` are set
on every query of ModHouse, the statements of your SQL included, e.g.
`distributed_ddl_task_timeout` or `max_execution_time`. `dial_timeout` (default 5s) bounds
connecting.

`http_url` is the HTTP endpoint the scenarios run over. It logs in with the same user and
password. It is needed only by a project with scenarios ([TESTING.md](TESTING.md)).

## Topology

### Single node

The default. State tables use `MergeTree`; SQL has no `ON CLUSTER`.

### Cluster

```yaml
topology:
  mode: cluster
  cluster: "{cluster}"          # a macro, or the cluster name from remote_servers
```

and `state: {insert_quorum: 2}`: the replicas that confirm every state write.

with `connection.settings: {distributed_ddl_task_timeout: "600"}` for long `ON CLUSTER`
statements.

What ModHouse expects from the cluster:

- `ON CLUSTER` DDL works: ClickHouse Keeper (or ZooKeeper) and the cluster in
  `remote_servers`. ModHouse waits until every host has executed a statement
  before it starts the next one. A host that fails, or misses
  `distributed_ddl_task_timeout`, fails the migration.
- The macros your SQL uses (`{cluster}`, `{shard}`, `{replica}`, …) are defined on
  every server.
- With `Replicated*` engines written without arguments, `default_replica_path` and
  `default_replica_name` are equal on every server, and their macros defined; preflight
  reads them with `clusterAllReplicas(<cluster>, system.server_settings)`.
- `keeper_map_path_prefix` is set in the server config. The lock of a cluster uses
  `KeeperMap` (a single server locks without Keeper).
- The user may read `clusterAllReplicas(<cluster>, system.tables)` and
  `clusterAllReplicas(<cluster>, system.clusters)`. `verify` (also after `install`)
  checks every replica with them; an RMV (or an object with `replicas: one` in `objects`
  of its module.yaml) must exist on one replica of the cluster, one with
  `replicas: one_per_shard` on one replica of every
  shard (the shard of a replica being the row of `system.clusters` it marks `is_local`).

The project's SQL carries the topology. Schema files and migrations contain
`ON CLUSTER '{cluster}'` and `Replicated*` engines. Rule `on_cluster` checks the schema
files and the migrations. The state
tables follow `topology`: `ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')`
unless `state.engine` says otherwise.

### Replicated database

For a database created with engine `Replicated` (its log applies every DDL statement on
every replica, also on one that was down, when it returns):

```yaml
topology:
  mode: replicated
  cluster: "{cluster}"          # the cluster of remote_servers over the replicas
```

The project's SQL is written for it: no `ON CLUSTER` (the database refuses it, and rule
`on_cluster` reports it) and `Replicated*` engines without arguments (the database chooses
the path). Every object is on every replica, so nothing places an object on one replica.

ModHouse keeps one journal for all shards, waits for the active replicas only (an inactive
one is a warning, and catches up from the log of the database), and creates the scratch
databases of `check` and `schema refresh` with the same engine.

A refreshable view on more than one shard needs `APPEND`, and on the Keeper of 25.x the
feature flag `create_if_not_exists`; preflight says so before anything is applied. The
details: [CONFIG.md, "Replicated mode"](../spec/CONFIG.md#replicated-mode).

Development and CI need a `Replicated` database too, on Keeper: the cluster of one
below, with the database created as
`CREATE DATABASE <db> ENGINE = Replicated('/clickhouse/databases/<db>', '{shard}', '{replica}')`.

### Cluster of one

A cluster project needs a cluster wherever it runs, including laptops and CI, because
ModHouse does not rewrite SQL per environment. One ClickHouse server can be that cluster:
it runs Keeper in-process and lists itself as the only replica.

```xml
<!-- config.d/cluster-of-one.xml -->
<clickhouse>
    <keeper_server>
        <tcp_port>9181</tcp_port>
        <server_id>1</server_id>
        <log_storage_path>/var/lib/clickhouse/coordination/log</log_storage_path>
        <snapshot_storage_path>/var/lib/clickhouse/coordination/snapshots</snapshot_storage_path>
        <raft_configuration>
            <server><id>1</id><hostname>localhost</hostname><port>9234</port></server>
        </raft_configuration>
    </keeper_server>
    <zookeeper>
        <node><host>localhost</host><port>9181</port></node>
    </zookeeper>
    <remote_servers>
        <dev>
            <shard>
                <internal_replication>true</internal_replication>
                <replica><host>localhost</host><port>9000</port><user>default</user><password>dev</password></replica>
            </shard>
        </dev>
    </remote_servers>
    <macros>
        <cluster>dev</cluster>
        <shard>01</shard>
        <replica>replica1</replica>
    </macros>
    <keeper_map_path_prefix>/keeper_map_tables</keeper_map_path_prefix>
</clickhouse>
```

The `user` / `password` of the replica are what the server uses to connect to itself
for `ON CLUSTER` DDL; they must match a real user (here `default` with the password
`dev`).

[`examples/shop`](https://github.com/gchernikov/modhouse/tree/main/examples/shop) runs this way: see its `compose.yml` and
`clickhouse/cluster-of-one.xml`. Production uses the same modules with
`topology.cluster: "{cluster}"`. The macro resolves to the real cluster name there.

`state.insert_quorum` must not exceed the number of replicas, so leave it at 0 for a
cluster of one.

## Folders, tags and the objects of a module

`schema/` has no phases: keep it flat or use any folders that help people find things
(`kafka/`, `billing/`). Folders never change the order — `schema refresh` derives it from
the references of the objects and records it in `schema.lock` (one per module, commit it).

The files of `schema/` are written by `modhouse schema refresh` from the migrations (or by
`modhouse schema dump` when a database is taken over), never by hand: a change is a
migration followed by a refresh. A file edited by hand fails the refresh and
`modhouse check consistency` as edited without a migration (revert it, or make the change
a migration); when a migration changes the same object, the refresh rewrites the file from
the migrations.

`lint` refuses a file that the lock does not list.

A folder says two things without any config. Its name is a **tag** of everything below
it, and a folder named like a layer (`schema/core/`, `schema/mart/`) gives its layer
([POLICY.md](POLICY.md#layers-and-model-checks)). Built in: RMVs live on one replica and
are created without `ON CLUSTER`, and tables of streaming engines (`Kafka`, `RabbitMQ`,
`NATS`, `FileLog`, `S3Queue`, `AzureQueue`) get the tag `external`.

```text
modules/shop/schema/
  kafka/kafka_order_v1_event.sql  # tags external (its engine) and kafka
  partners/partner_feed.sql       # a URL table: tag partners
  core/customers.sql              # tag core, layer core
```

`--skip-tag partners` leaves out the tagged objects **and everything that references
them**; `--skip-tag external` does the same for the streams — the MV over a Kafka table,
the MV writing into a Kafka table — e.g. in a CI job without Kafka. The flag applies to one run only. Pass it to every command of that
environment (`install`, `verify`, `test`). A module installed with `--skip-tag` does not
get the skipped objects from a later `install` without the flag.

## Rules

Two kinds of checks run on the files:

- A **project error** is certain to fail or to give a wrong result (a malformed section
  marker, a version used twice, a cycle of modules). It has no settings, and `install`
  stops on one before any change.
- A **rule** has one setting, its level, set once for the project: `error` fails `lint`
  and `check`, `warning` is reported only, `disabled` turns it off. Rules never run in
  `install`, so none of them stops a deployment.

The defaults are in [RULES.md](../spec/RULES.md): the rules of the data model (`naming`,
`layer_order`, the model checks) are disabled until a project turns them on.

```yaml
rules:
  naming: error                  # short form: only the level
  idempotent_ddl: warning
  module_dependencies: disabled  # the database-level check of `modhouse test`
  single_writer:                 # full form: the level next to the parameters
    level: warning
    scope: raw
```

What is special about an object is said by its module, in `objects` of its
`module.yaml`, by name or pattern — a rule that does not apply to it, with the reason; a
placement other than the default; an object whose references `schema refresh` cannot
see. `modhouse.yaml` names no object:

```yaml
# modules/shop/module.yaml
objects:
  fct_all_orders:
    allow: {single_writer: "two sources unioned on purpose"}
  dict_rates:
    allow: {hidden_secret: "the password is a placeholder written by hand"}
  rmv_local_*:
    replicas: one_per_shard        # reads local tables: one copy on every shard
```

`lint` lists every allowed rule in a note. A statement of a migration takes an exception
on the line before it, with its reason:

```sql
-- +modhouse allow non_idempotent_statement: a one-off fill of a new table
INSERT INTO orders_daily SELECT … FROM orders;
```

An exception names rules that exist and has a reason; a project error cannot be
allowed. Adding one to an applied migration is not an edit of it.

Rule `naming`, once turned on, checks nothing until the config gives patterns, matched
against the name after the module prefix ([POLICY.md, "Naming"](POLICY.md#naming)): a built-in standard,
patterns by kind, role (`stream`, `raw`) and engine, or both:

```yaml
naming:
  standard: recommended
  engines: {RabbitMQ: "rmq_*", Distributed: "dist_*"}
```

## Settings per environment

| Setting | Local | CI | Shared development environment | Production |
|---|---|---|---|---|
| `test_environment` | true | true | false | false |
| `allow_rollback` | true | true | true (if the team wants it) | false |
| `adopt.auto` | — | — | when taking over (see [MIGRATING.md](MIGRATING.md)) | when taking over |
| `lock.enabled` | true | true | true | true |

- `test_environment: true` allows the destructive operations: scenario data (truncate
  of every non-empty MergeTree table of the project's modules, then insert), and
  scratch databases for `check`, `check consistency` and `schema refresh`. ModHouse
  takes the setting on trust: set it only where the database of the DSN is disposable,
  never in production. Without it, `test` refuses when a module has scenarios, and
  `test --no-scenarios` runs only the checks that read.
- `allow_rollback: true` allows `rollback` and `reapply`.

<a id="stands-one-database-each-on-a-shared-cluster"></a>

## Development environments on a shared cluster

A shared cluster can host a separate database for each development environment. They
can all use the same ModHouse project. Choose the target database with `MODHOUSE_DSN`
or a variable in `connection.dsn`, and set the variables for that environment.

ModHouse isolates the following per database.

- **Journal.** The [state tables](../spec/STATE_TABLES.md) live in the target database.
- **Lock.** On a cluster, the KeeperMap path combines `lock.keeper_path_prefix` with
  the database name. On a single server, the lock tables live in the target database.
- **Unfinished `ON CLUSTER` DDL.** ModHouse waits for entries it sent for the target
  database.

Configure these settings separately for each development environment.

- **The Keeper path of a replicated table.** Two databases that create `t` with the same
  path fail ("Replica … already exists") or share data. Leave out the arguments
  (`ReplicatedMergeTree`, with `dump.replicated_args: omit`) so that the server's
  `default_replica_path` (`/clickhouse/tables/{uuid}/{shard}`) applies, or put
  `{database}` in the path.
- **Names of the database inside literals:** the `DB` of a dictionary source, a
  `Distributed` table, a `QUERY`. Use `currentDatabase()` where the server accepts it,
  else a variable per environment (`dump.database_var`).
- **What lives outside the database:** Kafka topics and consumer groups, users, named
  collections, files of a `FileLog`. A variable per environment (`TOPIC_PREFIX`).
- **Scratch databases** of `check consistency` and `schema refresh` are created on the
  same cluster, named `modhouse_scratch_*`, and need `test_environment: true`: run them
  in CI against a disposable ClickHouse server.
- **Clusters that share a Keeper**, with the same `keeper_map_path_prefix` on their
  servers and a database of the same name: their locks are one. Give each cluster its
  own `lock.keeper_path_prefix`.

In `topology.mode: cluster`, the distributed DDL queue is shared across the cluster. Each
host runs one task at a time by default, so a long `ON CLUSTER` statement in one
environment can delay the others. Set `distributed_ddl_task_timeout` high enough to cover
both the longest statement and its time in the queue. A timeout while a task is queued can
leave the deployment with `outcome_unknown`.

You can also increase
`distributed_ddl.pool_size` in the server configuration. In `topology.mode: replicated`,
each database applies DDL through its own log. See [the shared DDL queue in the server notes](https://github.com/gchernikov/modhouse/blob/main/docs/research/SERVER_FACTS.md#databases-of-one-cluster-share-the-queue-of-distributed-ddl-stands-2026-11-26).

## Lock

`install`, `adopt`, `rollback` and `reapply` take a lock when they have something to
do: a row in `KeeperMap` on a cluster, a generation of the table `modhouse_lock_g<N>`
on a single server, which needs no Keeper ([STATE_TABLES.md](../spec/STATE_TABLES.md)). Containers that run `install` on start can
then share a database: one applies the migrations, the others wait, plan again and
exit 0 — or, when the one they waited for failed, stop with `failed_meanwhile` without
running its migration again.

```yaml
lock:
  timeout: 30m       # how long a run waits; above your longest migration
  ttl: 2m            # a lock without heartbeat for this long may be taken over
```

The heartbeat renews the lock every `ttl / 3` while a statement runs, so `ttl` does not
depend on how long a migration takes: it is how long the lock of a run that died (killed,
out of memory, its node lost) blocks the database.

- With `timeout` above `ttl`, the next run waits, takes that lock over and goes on.
- Below it, the next runs fail with `lock_conflict` until the lock is older than `ttl`.

The age is measured by the clocks of the servers (`now64()` of the one that wrote the
heartbeat and of the one that reads it): keep them synchronized (NTP). A long `ON CLUSTER`
statement needs `distributed_ddl_task_timeout` above its duration (`connection.settings`),
or it ends as `outcome_unknown` while its task keeps running.

Keep the bounds in step: `lock.timeout` above `lock.ttl` (the next run takes over the
lock of a run that died), `distributed_ddl_task_timeout` above the longest `ON CLUSTER`
statement and any work other environments may queue before it, and the grace period of a pod
(`terminationGracePeriodSeconds`) at 30 s or more, the time a stopped run takes to
record its outcome and release the lock. The other bounds are fixed ([STATE_TABLES.md](../spec/STATE_TABLES.md),
"Timeouts").

`--no-lock` skips it for one run. The lock of a run that died is taken over by the next
run after `ttl`; to free it at once, see the playbook ("A lock left behind").
`lock.enabled: false` turns the lock off, for a database only one process deploys to.

## Parallel install

A fresh install (and the scratch databases of `modhouse check`) creates the schema
objects that do not depend on each other at the same time, four at a time by default.
On a cluster each `ON CLUSTER` statement mostly waits for every host to confirm, so
this makes the install two to three times faster. Migrations always run one by one.

```yaml
install:
  parallel: 4        # 1 creates the objects one by one
```

The server runs the distributed DDL of one host with `distributed_ddl.pool_size`
threads (default 1); a larger pool helps parallel installs further.

## dump

`schema dump` and `schema refresh` turn objects back into files. `schema/` and `schema.lock`
look the same whatever the values of the variables where they were generated:
`schema refresh` keeps the files of unchanged objects verbatim and writes a changed one
from the statement that defined it, with its placeholders
([How schema refresh works](../spec/SCHEMA_REFRESH.md#files-from-the-history)). The `dump` section covers what is not a
variable:

```yaml
dump:
  database_var: CH_DB            # database name inside string literals → ${CH_DB}
  replicated_args: omit           # leave out Keeper arguments equal to the server's defaults
```

- A placeholder stands where refresh writes it back by its place: the value of a setting
  of a table or its engine, the TTL of a table, an argument of an engine that names a
  resource of the environment (a cluster, an address, a user, a password), a key of the
  `SOURCE` of a dictionary, or the database variable
  ([the full list](../spec/MODULE_FORMAT.md#where-a-placeholder-may-stand)). Not in a
  column, a query or a name: rule `placeholder_place` reports it and refresh refuses it.
  Values that differ between environments are best kept in named collections, which the
  schema only names.

    An object with placeholders can be changed by any `ALTER`: refresh writes the DDL of
    the server with each placeholder at its place, from the statement that wrote the
    place last (`MODIFY SETTING`, `MODIFY TTL`, else the `CREATE`). Refused: a `CREATE …
    AS` of such an object, and a `RENAME COLUMN` of a column its TTL names without a
    `MODIFY TTL` after it
    ([If schema refresh refuses](MIGRATION_PLAYBOOK.md#if-schema-refresh-refuses)).

    A Kafka table and a dictionary have no `ALTER` of their settings (the server refuses
    it): define them again with a full `CREATE` in a migration (after `DROP`, or under
    another name and `RENAME`).
- The variables of the test server may have any values, empty or equal to each other:
  refresh finds where a placeholder goes by its place in the object, not by its value.
- `schema dump` of a live database has no history: it writes the values and
  `PASSWORD '[HIDDEN]'`, which `lint` refuses until you write the placeholder; turn the
  other values that differ between environments into placeholders by hand, once. With
  `--portable` it writes the hidden secrets and the addresses as variables itself and
  lists them for `vars` ([portable dump](../spec/CLI.md#portable-dump)).
- Keeper arguments of replicated engines. `schema refresh` writes them as the
  statement that defined the object wrote them, also for an object changed by `ALTER`
  (whose file comes from the server): left out stays left out, an explicit path stays
  as written. `dump.replicated_args` applies to `schema dump` of a live database and to
  objects without such a statement:
    - `omit` leaves out the arguments equal to the server's `default_replica_path` and
      `default_replica_name` (`ENGINE = ReplicatedMergeTree`, `…(updated_at)`) and keeps
      the others as reported; the recommended form
      ([MIGRATION_PLAYBOOK.md](MIGRATION_PLAYBOOK.md#replicated-tables));
    - a template such as `"'/clickhouse/tables/{uuid}/{shard}', '{replica}'"` replaces
      them: use `{uuid}` (tables recreated with `EXCHANGE TABLES` keep their own Keeper
      paths) and `{shard}` (each shard its own path);
    - unset keeps them as ClickHouse reports them, with the database name in the path
      turned back into `{database}`.

## graph

`schema refresh` builds the graph of your objects (what references what) from a scan of
the DDL, checks it against the server and records it in `schema.lock`, with the order
class of every object:

- *passive*: receives data only through `INSERT`;
- *trigger*: an MV on a passive table;
- *initiator*: anything that can write data by itself — refreshable views, MVs on Kafka
  and other streaming engines, tables of an engine ModHouse does not know.

`modhouse plan --explain` shows it. The defaults cover the engines of ClickHouse; the
`graph` section extends them:

```yaml
graph:
  passive_engines: [MyProxyEngine]   # receives data only through INSERT
  streaming_engines: [MyQueue]       # lazy streaming: an MV on it starts a flow
```

`schema refresh` refuses a reference it cannot follow — a dictionary name built by an
expression (`dictGet(concat('d_', x), …)`), a `Merge` table or `merge()`, `remote()` /
`cluster()` — and points at the line. Write the name literally, or declare the object
opaque in its module (`objects: {v_report_by_name: {opaque: true}}` in module.yaml): it is
then an initiator.

## Keys for your own use

Keys starting with `x-` are ignored by ModHouse: notes or settings of your own tooling
may live in the same file.
