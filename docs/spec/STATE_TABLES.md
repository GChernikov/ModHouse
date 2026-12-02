# State tables

Status: specification for v0.1. **Public contract**: external
tooling may read these tables; after `v1.0` columns are only added, never renamed or
removed, within a major version.

All state tables live in the connection database. Names are configurable
(`state.*` in [CONFIG.md](CONFIG.md)); defaults are used below.

---

## Common rules

- Created by the tool with `CREATE TABLE IF NOT EXISTS`; in cluster topology with
  `ON CLUSTER <topology.cluster>`; in replicated topology without (the log of the
  database applies it on every replica), with
  `database_replicated_allow_replicated_engine_arguments = 1`: the explicit Keeper path
  of the state engine is one for every shard, the path the database would choose is one
  per shard, and another shard would see no journal.
- Engine: `state.engine` (`MergeTree` for single, `ReplicatedMergeTree(...)` for
  cluster; see [CONFIG.md](CONFIG.md)). The lock uses `KeeperMap` on a cluster and tables of its own
  on a single server ("modhouse_lock").
- Writes use `insert_quorum` in cluster topology, plus `connection.settings` (per-query
  settings). The quorum is `state.insert_quorum` when set (`0` turns it off),
  otherwise the number of replicas of the versions table, read once per run from
  `system.replicas.total_replicas` (0 for an engine that is not replicated), a majority
  of them in replicated topology (a replica may be down there). With a
  quorum, reads use `select_sequential_consistency = 1`, so a run connected to another
  replica sees every quorum write.
- Every statement ModHouse sends (state writes and DDL, user SQL) carries
  `log_comment = {"tool":"modhouse","database":"<db>","run":"<run_id>"[,"file":"<path>"[,"section":"up|down"],"statement":<n>]}`:
  the run (`run_id` of the JSON document, [OUTPUT.md](OUTPUT.md#output)) and, for user SQL, the file, the
  section of a migration (none for a schema file) and the number of the statement in
  it, from 1. It shows in `system.query_log` of every host that ran the statement and
  in the queue of distributed DDL (below), which is how a failed run is read back from
  the server. `tool` stays first. `connection.settings` may not set `log_comment`.
- Every write is synchronous (`async_insert = 0`: 26.8 inserts asynchronously by default,
  and an asynchronous insert waited for a replica that did not fetch) and carries a
  unique `insert_deduplication_token`. Replicated tables
  deduplicate an insert by the block as sent, before the `event_at` default, so an
  event identical to an earlier one (executed → rollback → executed with the same
  duration) would otherwise be dropped silently. `insert_deduplicate = 0` is not enough: in 26.x `deduplicate_insert`
  supersedes it.
- Rows are **append-only**: the tool never updates or deletes rows of `modhouse_versions`
  (no mutations, no lightweight deletes on replicated tables).
  `modhouse_versions` is an event journal; rollback and reapply are new events, and the
  current state is derived from the latest event per key (below).
- State tables are excluded from `diff`, `schema dump`, consistency DDL
  comparison and from the truncation of the scenarios in tests.

State schema evolution: additive only — new columns via
`ALTER TABLE ... ADD COLUMN IF NOT EXISTS`, new tables via `CREATE TABLE IF NOT EXISTS`,
applied by `install` / `adopt` before they apply anything.

## Cluster mode detection

| `modhouse_versions` | Mode |
|---|---|
| absent | fresh (or unmanaged — see guard) |
| present | managed |

Unmanaged-schema guard: in "fresh" mode, if any object declared in `schema/` of the
selected modules already exists in the database, `install` refuses and suggests `adopt`.

## modhouse_versions

Event journal of migration versions per module.

```sql
CREATE TABLE IF NOT EXISTS modhouse_versions ON CLUSTER '{cluster}'   -- ON CLUSTER only in cluster topology
(
    module       String,
    version      Int64,                      -- the number of the file name (a timestamp); 0 = module baseline
    action       LowCardinality(String),     -- bootstrap | adopt | executed | failed | unknown | rollback | reapply
    file         String,                     -- file name, e.g. 20260309114700_add_col.sql; '' for version 0
    checksum     String,                     -- SHA-256 hex of the raw file at the time of the event; '' for version 0
    content      String,                     -- raw file content for applying events (executed / reapply / bootstrap / adopt);
                                             -- rollback and reapply run the Down section of the content as applied
    error        String,                     -- failed, unknown: error message; otherwise ''
    event_at     DateTime64(6) DEFAULT now64(6),  -- microseconds: rollback + reapply of a fast
                                                  -- migration must not share a timestamp
    duration_ms  UInt64,                     -- 0 for recorded (not executed) events
    applied_by   String,                     -- host / CI job identifier
    tool_version String,
    alias        Nullable(String),           -- the migration's aliases (MODULE_FORMAT.md, "Aliases"):
                                             -- its names in the previous migrator, separated by
                                             -- spaces; NULL without one
    run_id       String                      -- the run that wrote the event: run_id of the JSON document
                                             -- (OUTPUT.md) and of the marker of its statements; '' for an
                                             -- event written before the column
)
ENGINE = ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/modhouse_versions', '{replica}')  -- single: MergeTree
ORDER BY (module, version, event_at)
```

Actions:

| Action | Written when | Version counts as applied after it |
|---|---|---|
| `bootstrap` | module installed from `schema/`: one event for version 0 and one per migration file (not executed) | yes |
| `adopt` | `adopt` / auto-adopt: same events as bootstrap (not executed); with `adopt.previous` only for the migrations the previous migrator applied, the others are executed (`executed`) | yes |
| `executed` | migration executed successfully (also: fresh install of a module **without** `schema/`, where every migration is executed) | yes |
| `failed` | a statement of the migration (Up, or Down during `rollback` / `reapply`) failed; `error` set, naming the statement (`statement 2 of 3 (line 14): …`), prefixed `down: ` for Down | no |
| `unknown` | as `failed`, but the outcome of the statement is unknown: it may have run ("Unknown outcome") | no |
| `rollback` | `Down` executed successfully (`rollback`, and the first half of `reapply`) | no |
| `reapply` | after the `rollback` event of `reapply`: `Up` of the current file executed; `checksum` and `content` = new file | yes |

`reapply` therefore writes two events, `rollback` then `reapply`: if its `Up` fails, the
journal says the version was rolled back and its Up failed (pending), which is what the
database has. A failed `Down` makes the version pending too: Down statements may have
run half-way, and the idempotent Up restores the version on the next `install`.

Derived state (what all commands use):

- Latest event per `(module, version)` = `argMax(action, event_at)`. Events of one key
  are written sequentially by one process under the lock, and `event_at` has
  microsecond precision, so they do not tie. Events written in one statement (bootstrap
  / adopt) share a timestamp but have distinct keys.
- **Applied** versions: latest action ∈ {`bootstrap`, `adopt`, `executed`, `reapply`}.
- **Pending** = migration files whose version is not applied (never recorded, or latest
  action `failed` / `rollback`).
- A module is **installed** iff version 0 is applied.
- **Edited applied migration**: file checksum ≠ `checksum` of the latest applying event →
  error ([CLI.md](CLI.md) `install`), fixed with `reapply` where rollback is allowed.
- `status` shows the derived state plus the last `failed` or `unknown` event of every pending
  version.

### Fresh install of a module

- Module **with** `schema/` (at least one schema file): apply `schema/`, then write
  `bootstrap` events for version 0 and every migration file — migrations are not
  executed, the schema already reflects them.
- Module **without** `schema/` (migration-only, level 0): write `bootstrap` for version 0,
  then execute every migration in order (`executed` events).

### Partial failure (ClickHouse DDL is not transactional)

**A failed statement.** A migration is executed statement by statement. On the first
failing statement the tool stops, writes a `failed` event and exits 1; earlier statements
of that migration stay applied. The error of the event starts with the index of the failed
statement, the number of statements of the section and its line in the file:
`statement 2 of 3 (line 14): …` (`down: statement …` for Down). The debug log
(`--log-level debug`) prints every executed statement.

**Recovery** is to run `install` again: the migration is still pending and is executed
**from its first statement**. Therefore every statement must be safe to repeat:

- rule `idempotent_ddl` enforces `IF [NOT] EXISTS` for `CREATE` / `DROP` and
  `ADD / DROP COLUMN`, `ADD / DROP INDEX`, `ADD / DROP PROJECTION`;
- `non_idempotent_statement` warns of `RENAME`, `EXCHANGE` and `INSERT`;
- other statements (e.g. `INSERT ... SELECT` backfills) must be written idempotently by
  the author ([migration playbook](../guides/MIGRATION_PLAYBOOK.md#backfills)).

`IF [NOT] EXISTS` makes a statement safe to repeat, not right: it does not check that an
existing object is the one the statement describes. A `failed` event means the server
refused the statement; an `unknown` one that its answer was lost and the statement may
have run or still be running: find out first ([If a deployment
fails](../guides/MIGRATION_PLAYBOOK.md#if-a-deployment-fails)). The file of a failed (not
applied) migration may be edited before the re-run.

**Cluster: a statement is done only when every host has executed it.** `ON CLUSTER`
statements (schema files, migrations, state DDL) run with
`distributed_ddl_output_mode = 'throw'`, set explicitly per query, so that a server or
profile default (`never_throw`, `null_status_on_timeout`) cannot make ModHouse continue
while hosts lag (`none` still throws; only the result set is suppressed): with a user
profile of `never_throw`, a statement failing on another host fails the migration.

- An error on any host, or `distributed_ddl_task_timeout`, is a failure of that statement
  (`failed` event). The next statement (e.g. an MV after its target table) never starts
  against a host that has not caught up.
- The timeout may be raised via `connection.settings`; overriding the output mode is
  rejected.
- **Replicated topology:** `'throw_only_active'`. A statement is done when every active
  replica has executed it; an inactive replica applies the log of the database in its
  order when it is back ([SERVER_FACTS, "A `Replicated` database on two
  shards"](https://github.com/gchernikov/modhouse/blob/main/docs/research/SERVER_FACTS.md#a-replicated-database-on-two-shards-m7-2026-11-25)).
  A replica that has just stopped counts as active until its Keeper session expires: the
  statement then hits the timeout, as on a cluster.

**Unknown outcome.** Two cases leave the result of a statement unknown.

1. The client dies, or the answer to a statement it sent is lost:
    - the connection breaks;
    - the run is canceled (a signal, a lost lock);
    - the statement is killed (`QUERY_WAS_CANCELLED`, 394);
    - the server lost Keeper while running it (`KEEPER_EXCEPTION`, 999), or could not reach
      another server it needed (`ALL_CONNECTION_TRIES_FAILED`, 279: a part may have reached
      the others);
    - the statements ran and the journal did not take their event. A write of the journal
      under the lock waits as long as the lock holds — a quorum insert waits for the
      slowest replica, and for Keeper as long as Keeper does not answer — and at most 30 s
      without a lock ("Timeouts").
2. An `ON CLUSTER` statement hit `distributed_ddl_task_timeout`, or another statement
   `TIMEOUT_EXCEEDED` (159, a mutation): ClickHouse **keeps executing the task in the
   background**.

Then:

- A client that lives writes an `unknown` event (best effort, at most 10 s: the journal
  may be out of reach too), never `failed`, unless it lost the lock: a run that lost the
  lock writes nothing to the journal, which the run that took the lock over holds; the
  event is still a step of its report.
- The migration is still pending and is re-run from its first statement (idempotency as
  above). The error of the run has the code `outcome_unknown`
  ([OUTPUT.md](OUTPUT.md#error-codes)).
- The statements of a file run on a connection of their own, so a statement whose
  connection broke after it was sent is never sent again within the run.

**Unfinished DDL before a run.** Because of case 2, in cluster topology, before applying
anything (under the lock), `install`, `adopt`, `rollback` and `reapply` check the
distributed DDL queue for unfinished entries that ModHouse sent for the connection
database. They wait for them up to `lock.timeout`, and otherwise refuse (exit 1, entries
listed).

- An entry is the database's when the `log_comment` of its settings (the query settings
  the initiator sent, kept per entry on 25.3 / 26.10) is the ModHouse marker of the
  database (`tool` = `modhouse`, `database` = the current database). The queue has no
  database column, and its query text is formatted by the initiator, so neither identifies
  the database reliably. Distributed DDL sent by other tools is not waited for.
- An entry is unfinished on every host of its `hosts` without a node under `finished`
  (Active: under `active` too).
- The queue is read in Keeper through `system.zookeeper` at `topology.ddl_queue_path`
  (`distributed_ddl.path` of the server, default `/clickhouse/task_queue/ddl`; a path not
  in Keeper is an error), not through `system.distributed_ddl_queue`, which up to 25.x
  fails with `No node` while ClickHouse removes old tasks ([SERVER_FACTS, "Reading the
  distributed DDL
  queue"](https://github.com/gchernikov/modhouse/blob/main/docs/research/SERVER_FACTS.md#reading-the-distributed-ddl-queue-h13b-2026-11-11)).
  `system.zookeeper` skips a vanished node. Other Keeper errors are retried for up to a
  minute.
- **Replicated topology:** user SQL has no `ON CLUSTER` and does not use the queue.
  Unfinished DDL is an active replica behind the log of the database (`system.clusters`,
  the cluster ClickHouse names after the database: `is_active`, `replication_lag`), waited
  for up to `lock.timeout`, then `ddl_pending` with the replicas and their lag. An
  inactive replica is not waited for (the warning `replica_inactive`): a statement sent
  later does not overtake an earlier one on it.

**Failed meanwhile.** A run plans before it takes the lock and again under it. When the
plan under the lock finds, as the latest event of a version of the modules of the run, a
`failed` or `unknown` event of another run that the plan before the lock did not have,
that run failed while this one waited. The modules of the run are, for `install` and
`adopt`, the selection with its dependencies; for `rollback` and `reapply`, every module
of the journal.

- `install`, `adopt`, `rollback` and `reapply` then stop before any statement with the
  code `failed_meanwhile` (exit 1, the versions with the run and the error of their
  event), instead of running the migration again — or, for `rollback`, the version before
  it, which is now the latest applied.
- Events are told apart by run, action and `event_at`, not by the clock of the client.
- A run started after the failure plans with its event and runs the migration again, as
  after any failure. A run that died wrote no event: the run that takes its lock over runs
  the migration again.

**Bootstrap** of a module with `schema/`, and adopt, write the version-0 event **last**,
so a module interrupted during bootstrap is still "not installed" and is bootstrapped
again on the next run (schema files are idempotent by `idempotent_ddl`). A migration-only
module writes version 0 first; its migrations are then recorded one by one as they
succeed, and an interrupted run continues with the pending ones.

## modhouse_lock

When every starting instance of a service runs `install` (deploy via a container
entrypoint), several runs start at the same time; without a lock, auto-adopt and
non-idempotent statements such as backfills could run twice.

`lock.enabled`: `true` (default) or `false`; `--no-lock` turns it off for one run.

One mechanism per topology, never a fallback:

- a cluster (`cluster`, `replicated`) locks with a row of a `KeeperMap` table, which needs
  ClickHouse Keeper and `keeper_map_path_prefix` in the server configuration (when
  `KeeperMap` is unusable the command fails with a clear error);
- a single server, which has no Keeper by default (without it `KeeperMap` cannot be
  created at all), locks with generations of a table ("Single server" below).

The waiting, the heartbeat, the fencing of statements and the release are the same.

### Cluster

```sql
CREATE TABLE IF NOT EXISTS modhouse_lock ON CLUSTER '{cluster}'
(
    name         String,                     -- always 'migrate': one lock per database
    owner        String,                     -- host:pid:run_id
    acquired_at  DateTime64(3),
    heartbeat_at DateTime64(3)
)
ENGINE = KeeperMap('/modhouse/<database>')    -- <lock.keeper_path_prefix>/<database>
PRIMARY KEY name
```

A table created on one server, or `ON CLUSTER`, cannot be the lock of a cluster: a table
created without `ON CLUSTER` on one server does not stop a run whose connection a
balancer sends to another, and with one host down `CREATE TABLE … ON CLUSTER` answers its
winner with `TIMEOUT_EXCEEDED` after `distributed_ddl_task_timeout`, so the winner does
not know it won (26.8, probed 2026-11-28).

### Protocol

The steps of a cluster. A single server plans, re-plans and fences its statements the
same way (steps 1, 3 and the check of step 4), and takes, renews, takes over and releases
its lock as in "Single server" below (steps 2 and 4–7).

1. **Plan without lock.** Compute the plan; if nothing is pending, exit without locking.
   An error of this plan is not final when the lock is on (another run may be creating
   the state tables, so the state looks inconsistent or unmanaged for a moment): the run
   takes the lock and the plan under the lock decides.
2. **Acquire.**
   `INSERT INTO modhouse_lock SETTINGS async_insert = 0 VALUES ('migrate', <owner>,
   now64(3), now64(3))` with `keeper_map_strict_mode = 1`.
   Strict mode makes the insert fail if the key exists (compare-and-set in Keeper).
   On failure: wait and retry until `lock.timeout`; report the current owner.
3. **Re-plan under the lock** and apply the new plan (another run may have applied
   everything meanwhile).
4. **Heartbeat** every `ttl / 3`: update `heartbeat_at` of the own row
   (`ALTER TABLE ... UPDATE ... WHERE name = 'migrate' AND owner = <owner>`), then read
   the row; if it no longer belongs to the owner (taken over), the operation is canceled
   (`lock lost`). Before every statement of user SQL the run checks that a heartbeat
   was confirmed (written and read back as its own) within `lock.ttl`; otherwise it
   stops with `lock lost` too: a process paused past the TTL (GC, `SIGSTOP`, a suspended
   VM) may have lost the lock to a takeover its heartbeat has not seen yet. A statement
   already sent is not fenced.
5. **Stale takeover.** If `now - heartbeat_at > lock.ttl` (both `now64()` of servers:
   their clocks are taken as synchronized, GUESSES K19), update the row in place to the
   new owner (`ALTER TABLE ... UPDATE owner = <owner>, acquired_at = now64(3),
   heartbeat_at = now64(3) WHERE name = 'migrate' AND owner = <seen owner> AND
   heartbeat_at = <seen heartbeat>`, compare-and-swap), then read the row: the
   contender it names holds the lock, the others wait again.
6. **Release** in `defer`: delete the row `WHERE name = 'migrate' AND owner = <owner>`,
   again for up to 10 s (the server may be restarting), also after a signal. A lock
   not released then is the warning `lock_release_failed`, not a failure of the run: it
   is taken over after `lock.ttl` (step 5), or deleted by hand (step 7). A first
   signal (`SIGTERM`, `SIGINT`) stops the run this way; a second one ends the process at
   once, without its document.
7. **By hand**, in an emergency (a lock the next run cannot take over: the clocks of the
   servers apart, `lock.timeout` below `lock.ttl`): `ALTER TABLE modhouse_lock DELETE
   WHERE name = 'migrate'` deletes the row
   unconditionally; a run that still holds it stops with `lock_lost`
   ([MIGRATION_PLAYBOOK.md, "A lock left behind"](../guides/MIGRATION_PLAYBOOK.md#a-lock-left-behind)).

**Statements:**

- The strict insert fails with `KEEPER_EXCEPTION` "Node exists"; the run then reads the
  row to tell a held lock from an unusable KeeperMap ("Node exists" and no row: released
  meanwhile, try again).
- Heartbeat, takeover and release are
  `ALTER TABLE modhouse_lock UPDATE / DELETE WHERE ...` (KeeperMap mutations are
  synchronous), all with `keeper_map_strict_mode = 1`: without it KeeperMap reads the row
  and then writes or removes it with no version check, so a contender that read a stale
  row could remove the row another run had just taken, and the heartbeat of a lost owner
  could write over the new one.
- The takeover updates the row instead of deleting it and inserting a new one: a row
  created again starts at the same Keeper version, so a contender's versioned delete of
  the stale row could remove it; an update raises the version, so one update applies
  ([GUESSES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/GUESSES.md),
  50).
- `heartbeat_at` is compared as `toString(heartbeat_at)`.

### Single server

The lock is a generation of the lock table: a table `modhouse_lock_g<N>` (`N` from 1),
its owner in the comment of the table, so that the owner exists with the table:

```sql
CREATE TABLE modhouse_lock_g<N>              -- no IF NOT EXISTS: one run creates it
(
    at       DateTime64(3) DEFAULT now64(3), -- a heartbeat, or the release
    released UInt8 DEFAULT 0
)
ENGINE = MergeTree
ORDER BY tuple()
COMMENT '<owner>'                             -- host:pid:run_id
```

The newest generation (the largest `N`) is the lock. It is held while it has no row
`released = 1` and its last row (the time of its creation without one, counted from the
second after `metadata_modification_time`, so that it never looks older than it is) is
younger than `lock.ttl`.

2. **Acquire.** Read the generations (`system.tables`). When there is none, or the newest
   is released, or it is stale (step 5), create the next one (`N + 1`; `1` without one)
   without `IF NOT EXISTS`: exactly one run creates a table, the others fail with
   `TABLE_ALREADY_EXISTS` and read the generations again. The creator reads them again
   too: when a newer generation exists, it created a number another run had already
   passed (it read the generations long before), and it gives up; otherwise it holds the
   lock and drops the older generations (`DROP TABLE … SYNC`; a failure is left to the
   next run, an older generation holds nothing). A held lock: wait and retry until
   `lock.timeout`; report its owner.
4. **Heartbeat** every `ttl / 3`: insert a row `released = 0` into the own generation,
   then read the generations; if the newest one is not the own (by number and owner) or
   is released, the operation is canceled (`lock lost`). The check before every
   statement is the same as on a cluster.
5. **Stale takeover** is the creation of the next generation (step 2): the run that took
   the lock and the one it took it from cannot both hold it, because only the newest
   generation is the lock.
6. **Release:** insert a row `released = 1` into the own generation, when it is still the
   lock. The table stays: the newest generation is never dropped, so the numbers only
   grow and a run that read the generations long ago always finds the newer one (step
   2). At rest one generation is left, released.
7. **By hand:** `INSERT INTO modhouse_lock_g<N> (released) VALUES (1)` into the newest
   generation; a run that still holds it stops with `lock_lost`. A generation is never
   dropped by hand: the numbers would go back, and a run that read them before could
   take a number that is in use.

What the server guarantees, and the lock relies on
([GUESSES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/GUESSES.md),
K21): a `CREATE TABLE` without `IF NOT EXISTS` of one name has exactly one winner (the
others `TABLE_ALREADY_EXISTS`); a table and its comment are visible to another connection
in `system.tables` as soon as the `CREATE` returns, and gone after `DROP`; the tables of
the lock, their comments and their rows survive a restart of the server;
`metadata_modification_time` has whole seconds.

The run needs `CREATE TABLE`, `DROP TABLE`, `SELECT` and `INSERT` on the database
(preflight checks them), as the names of the generations change. A schema object may not
be named like a generation (rule `unique_object_names`).

Commands that take the lock: `install` (incl. auto-adopt), `adopt`, `rollback`,
`reapply` (when there is something to apply). `plan`, `status`, `verify`, `test`,
`check consistency` never lock.

A run that waited for the lock re-plans; if nothing is pending it exits 0 — the normal
case for the second and further instances started by one deploy. Waiting longer than
`lock.timeout` → exit 1 with the current owner; a consuming project that deploys via an
entrypoint sets `lock.timeout` above its longest expected migration.

## Timeouts

What the configuration sets: `lock.ttl` (2m) and `lock.timeout` (5m),
`connection.dial_timeout` (5s), `distributed_ddl_task_timeout` in `connection.settings`
(the server's 180 s by default), `modhouse test --timeout` (10m). The bounds below are
fixed: each follows from another bound or from the server, so no project has a reason to
set it.

| Bound | Value | Why |
|---|---|---|
| a write of the journal | as long as the lock holds; 30 s without a lock | a quorum insert waits for the slowest replica, which may lag for minutes while Keeper answers (no reason to give up then), and for Keeper as long as it does not answer (the lock stops holding after `lock.ttl` without a heartbeat); an event not written leaves the outcome unknown ("Unknown outcome") |
| the `failed` or `unknown` event after an error | 10 s, best effort | the journal may be out of reach too |
| the release of the lock | 10 s, again every second | with the event above, within the 30 s a pod gets to stop; a lock not released is taken over after `lock.ttl` |
| the heartbeat of the lock | every `lock.ttl` / 3 | three tries before the lock may be taken over |
| errors of Keeper reading the queue of distributed DDL | retried for 1 minute | a node removed meanwhile, a Keeper briefly away |
| the first refresh of a refreshable view in the probe of `schema refresh` | 1 minute | the scratch database is empty; later: `probe_refresh_unfinished` |
| a scenario of `modhouse test`: the views settling, an HTTP request, the cleanup | 5 min, 5 min, 2 min | within `--timeout` |
