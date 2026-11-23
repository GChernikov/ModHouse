# State tables

Status: specification for v0.1. **Public contract**: external
tooling may read these tables; after `v1.0` columns are only added, never renamed or
removed, within a major version.

All state tables live in the connection database. Names are configurable
(`state.*` in CONFIG.md); defaults are used below.

---

## Common rules

- Created by the tool with `CREATE TABLE IF NOT EXISTS`; in cluster topology with
  `ON CLUSTER <topology.cluster>`.
- Engine: `topology.state_engine` (`MergeTree` for single, `ReplicatedMergeTree(...)` for
  cluster; see CONFIG.md). The lock table always uses `KeeperMap`.
- Writes use `insert_quorum` in cluster topology, plus `topology.settings` (per-query
  settings). The quorum is `topology.insert_quorum` when set (`0` turns it off),
  otherwise the number of replicas of the versions table, read once per run from
  `system.replicas.total_replicas` (0 for an engine that is not replicated). With a
  quorum, reads use `select_sequential_consistency = 1`, so a run connected to another
  replica sees every quorum write.
- Every statement modhouse sends (state writes and DDL, user SQL) carries
  `log_comment = {"tool":"modhouse","database":"<db>"[,"file":"<path>"]}`; it shows in
  `system.query_log` and in the queue of distributed DDL (below). `topology.settings`
  may not set `log_comment`.
- Every write carries a unique `insert_deduplication_token`. Replicated tables
  deduplicate an insert by the block as sent, before the `event_at` / `applied_at`
  defaults, so an event identical to an earlier one (executed → rollback → executed
  with the same duration; a repeatable checksum A → B → A) would otherwise be dropped
  silently. `insert_deduplicate = 0` is not enough: in 26.x `deduplicate_insert`
  supersedes it.
- Rows are **append-only**: the tool never updates or deletes rows of `modhouse_versions`
  and `modhouse_repeatables` (no mutations, no lightweight deletes on replicated tables).
  `modhouse_versions` is an event journal; rollback and reapply are new events, and the
  current state is derived from the latest event per key (below).
- State tables are excluded from `verify` extras, `diff`, `dump`, consistency DDL
  comparison and from fixture truncation in tests.

State schema evolution: additive only — new columns via
`ALTER TABLE ... ADD COLUMN IF NOT EXISTS`, new tables via `CREATE TABLE IF NOT EXISTS`,
applied by `install` / `adopt` before they apply anything. This lets v0.2 add the fingerprint table without
breaking v0.1 deployments.

## modhouse_fingerprints (v0.2)

After every successful `install`, `adopt`, `rollback`, `reapply` the tool records, per
module, the canonical DDL of the module's objects (same format as `schema.lock`,
MODULE_FORMAT.md). The drift gate compares the database with the
latest fingerprint, not with `schema/` of the main branch — so a rollback on a stand is
not drift, while manual changes are. Exact DDL defined in v0.2.

## Cluster mode detection

| `modhouse_versions` | `modhouse_repeatables` | Mode |
|---|---|---|
| absent | absent | fresh (or unmanaged — see guard) |
| present | present | managed |
| one of them | | error: inconsistent state |

Unmanaged-schema guard: in "fresh" mode, if any object declared in `schema/` of the
selected modules already exists in the database, `install` refuses and suggests `adopt`.

## modhouse_versions

Event journal of migration versions per module.

```sql
CREATE TABLE IF NOT EXISTS modhouse_versions ON CLUSTER '{cluster}'   -- ON CLUSTER only in cluster topology
(
    module       String,
    version      Int64,                      -- the number of the file name (a timestamp); 0 = module baseline
    action       LowCardinality(String),     -- bootstrap | adopt | executed | failed | rollback | reapply
    file         String,                     -- file name, e.g. 20260309114700_add_col.sql; '' for version 0
    checksum     String,                     -- SHA-256 hex of the raw file at the time of the event; '' for version 0
    content      String,                     -- raw file content for applying events (executed / reapply / bootstrap / adopt);
                                             -- rollback and reapply run the Down section of the content as applied
    error        String,                     -- failed: error message; otherwise ''
    event_at     DateTime64(6) DEFAULT now64(6),  -- microseconds: rollback + reapply of a fast
                                                  -- migration must not share a timestamp
    duration_ms  UInt64,                     -- 0 for recorded (not executed) events
    applied_by   String,                     -- host / CI job identifier
    tool_version String,
    alias        Nullable(String)            -- the migration's aliases (MODULE_FORMAT.md, "Aliases"):
                                             -- its names in the previous migrator, separated by
                                             -- spaces; NULL without one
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
  error (CLI.md `install`), fixed with `reapply` where rollback is allowed.
- `status` shows the derived state plus the last `failed` event of every pending version.

### Fresh install of a module

- Module **with** `schema/` (at least one schema file): apply `schema/`, then write
  `bootstrap` events for version 0 and every migration file — migrations are not
  executed, the schema already reflects them.
- Module **without** `schema/` (migration-only, level 0): write `bootstrap` for version 0,
  then execute every migration in order (`executed` events).

### Partial failure (ClickHouse DDL is not transactional)

- A migration is executed statement by statement. On the first failing statement the
  tool stops, writes a `failed` event and exits 1; earlier statements of that migration
  stay applied. The error of the event starts with the index of the failed statement,
  the number of statements of the section and its line in the file: `statement 2 of 3
  (line 14): …` (`down: statement …` for Down). The debug log (`--log-level debug`)
  prints every executed statement.
- Recovery = run `install` again: the migration is still pending and is executed **from
  its first statement**. Therefore every statement must be safe to repeat; rule
  `idempotent_ddl` enforces `IF [NOT] EXISTS` for `CREATE` / `DROP` and
  `ADD / DROP COLUMN`, `ADD / DROP INDEX`, `ADD / DROP PROJECTION`; other statements
  (e.g. `INSERT ... SELECT` backfills) must be written idempotently by the author
  ([migration playbook](../guides/MIGRATION_PLAYBOOK.md#backfills)).
- **Cluster: a statement is done only when every host has executed it.** `ON CLUSTER`
  statements (schema files, migrations, state DDL) run with
  `distributed_ddl_output_mode = 'throw'`, set explicitly per query so that a server or
  profile default (`never_throw`, `null_status_on_timeout`) cannot make modhouse continue
  while hosts lag (`none` still throws; only the result set is suppressed). Verified by an
  integration test: with a user profile of `never_throw`, a statement failing on another
  host fails the migration. An error on any host or `distributed_ddl_task_timeout` = failure of that
  statement (`failed` event); the next statement (e.g. an MV after its target table)
  never starts against a host that has not caught up. The timeout may be raised via
  `topology.settings`; overriding the output mode is rejected.
- **Unknown outcome.** Two cases leave the result of a statement unknown:
  (1) the client dies or the connection drops after sending a statement — no `failed`
  event is written; the migration is still pending and is re-run from its first
  statement (idempotency as above); (2) an `ON CLUSTER` statement hit
  `distributed_ddl_task_timeout` — ClickHouse **keeps executing the task on the hosts in
  the background**. Therefore, in cluster topology, before applying anything (under the
  lock) `install`, `adopt`, `rollback` and `reapply` check the distributed DDL queue
  for unfinished entries that modhouse sent for the connection database, wait for them
  up to `lock.timeout`, and otherwise refuse (exit 1, entries listed). An entry is the
  database's when the `log_comment` of its settings (the query settings the initiator
  sent, kept per entry on 25.3 / 26.10) is the modhouse marker of the database (`tool` =
  `modhouse`, `database` = the current database); it is unfinished on every host of its
  `hosts` without a node under `finished` (Active: under `active` too). The queue has no
  database column, and its query text is formatted by the initiator, so neither
  identifies the database reliably; distributed DDL sent by other tools is not waited
  for.
  The queue is read in Keeper through `system.zookeeper` at `topology.ddl_queue_path`
  (`distributed_ddl.path` of the server, default `/clickhouse/task_queue/ddl`; a path not
  in Keeper is an error), not through `system.distributed_ddl_queue`: up to 25.x that
  table reads every node of the queue in one Keeper transaction and fails with `No
  node` whenever ClickHouse removes old tasks meanwhile (more than
  `distributed_ddl.max_tasks_in_queue`, default 1000: any long-lived cluster) — on 25.5
  under DDL load 8 of 14 reads failed and a cleanup lasted minutes (H13b, 2026-11-11);
  `system.zookeeper` skips a vanished node. Other Keeper errors are retried for up to a
  minute.
- The file of a failed (not applied) migration may be edited before the re-run.
- Bootstrap of a module with `schema/` and adopt write the version-0 event **last**, so a
  module interrupted during bootstrap is still "not installed" and is bootstrapped again
  on the next run (schema files are idempotent by `idempotent_ddl`). A migration-only
  module writes version 0 first; its migrations are then recorded one by one as they
  succeed, and an interrupted run continues with the pending ones.
- Repeatables: a row is written only after successful execution; a failed repeatable is
  executed again on the next run.

## modhouse_repeatables

Append-only history of repeatable executions.

```sql
CREATE TABLE IF NOT EXISTS modhouse_repeatables ON CLUSTER '{cluster}'
(
    module       String,
    name         String,                     -- file name in migrations/repeatable/
    checksum     String,                     -- SHA-256 hex of the raw file
    applied_at   DateTime64(6) DEFAULT now64(6),
    applied_by   String,
    tool_version String
)
ENGINE = ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/modhouse_repeatables', '{replica}')  -- single: MergeTree
ORDER BY (module, name, applied_at)
```

Semantics:

- Current checksum of `(module, name)` = `checksum` of the row with the latest
  `applied_at`.
- A repeatable is executed when its file checksum differs from the current checksum (or
  no row exists); a row is written after successful execution.
- **Adopt** writes a row per repeatable with the current checksum **without executing**
  it, unless `--apply-repeatables` is given.
- Bootstrap executes repeatables (fresh-install behaviour).

## modhouse_lock

When every starting instance of a service runs `install` (deploy via a container
entrypoint), several runs start at the same time; without a lock, auto-adopt and
non-idempotent statements such as backfills could run twice.

`lock.enabled`: `auto` (default) = on in cluster topology, off in single topology;
`true` / `false` force it. Requires ClickHouse Keeper and `keeper_map_path_prefix` in the
server configuration; when the lock is on and `KeeperMap` is unusable, the command fails
with a clear error (no silent fallback); `--no-lock` overrides for one run.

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

### Protocol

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
5. **Stale takeover.** If `now - heartbeat_at > lock.ttl`, update the row in place to the
   new owner (`ALTER TABLE ... UPDATE owner = <owner>, acquired_at = now64(3),
   heartbeat_at = now64(3) WHERE name = 'migrate' AND owner = <seen owner> AND
   heartbeat_at = <seen heartbeat>`, compare-and-swap), then read the row: the
   contender it names holds the lock, the others wait again.
6. **Release** in `defer`: delete the row `WHERE name = 'migrate' AND owner = <owner>`.
7. **`modhouse unlock`** deletes the row unconditionally (operator action after a crash).

Statements (verified on 25.3, 25.8 and latest by the integration tests): the strict
insert fails with `KEEPER_EXCEPTION` "Node exists"; the run then reads the row to tell a
held lock from an unusable KeeperMap ("Node exists" and no row: released meanwhile, try
again). Heartbeat, takeover and release are `ALTER TABLE modhouse_lock UPDATE / DELETE
WHERE ...` (KeeperMap mutations are synchronous), all with `keeper_map_strict_mode = 1`:
without it KeeperMap reads the row and then writes or removes it with no version check,
so a contender that read a stale row could remove the row another run had just taken,
and the heartbeat of a lost owner could write over the new one. The takeover updates the
row instead of deleting it and inserting a new one: a row created again starts at the
same Keeper version, so a contender's versioned delete of the stale row could remove it
(two runs held the lock at once on 25.5 in the race test of H10, `TestStaleLockRace`,
also with a strict delete); an update raises the version, so one update applies. `heartbeat_at` is compared as
`toString(heartbeat_at)`.

Commands that take the lock: `install` (incl. auto-adopt), `adopt`, `rollback`,
`reapply` (when there is something to apply). `plan`, `status`, `verify`, `test`,
`check consistency` never lock.

A run that waited for the lock re-plans; if nothing is pending it exits 0 — the normal
case for the second and further instances started by one deploy. Waiting longer than
`lock.timeout` → exit 1 with the current owner; a consuming project that deploys via an
entrypoint sets `lock.timeout` above its longest expected migration.
