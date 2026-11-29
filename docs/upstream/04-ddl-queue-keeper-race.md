# 04. `system.distributed_ddl_queue` fails while old tasks are removed

Read [README.md](README.md) first. Kind of work: verification. The bug is already fixed
upstream; the expected outcome is **no PR**, a confirmation run, and a note for
ModHouse.

## The problem as ModHouse saw it

Probed on 25.5.11 (a cluster of two replicas with Keeper), on 2026-11-11:

- **The load.** Six sessions sent 3 000 `ON CLUSTER` statements while another session
  read `system.distributed_ddl_queue` in a loop.
- **The failures.** Once the queue passed `distributed_ddl.max_tasks_in_queue` (1 000)
  and the DDL worker started removing old tasks, 45 of 97 reads failed with
  `KEEPER_EXCEPTION` (999) "Transaction failed (No node)" for 16 s. Each failure was on
  another node:
  - `…/query-N`;
  - `…/query-N/active`;
  - `…/query-N/finished/ch1:9000`.

  Each node was really gone.
- **Retries do not help.** Before the queue was full and after the cleanup, every read
  passed. On a loaded machine the cleanup lasts minutes, so retries could not get
  through it.
- **`system.zookeeper` reads were unaffected.** Reading the same nodes through
  `system.zookeeper` never failed in the same runs.

ModHouse now reads the queue from `system.zookeeper`, which depends on the format of a
queue entry (version 5: `query:`, `hosts:`, `settings:` with `log_comment`,
`initial_query_id:`; children `active/<host>` and `finished/<host>`).

## What the source says

**25.5.11** (`src/Storages/System/StorageSystemDDLWorkerQueue.cpp`, `fillData`) reads
the entries and their status directories with the throwing multi-read forms:

```cpp
auto ddl_tasks_info = zookeeper->get(ddl_task_full_paths);
auto ddl_task_statuses = zookeeper->getChildren(ddl_task_status_paths);
```

One node removed between listing and reading fails the whole read.

**PR #86848 "Fix querying `system.distributed_ddl_queue`"** (commit `a236fcc39e`,
merged 2025-09-09, Bug Fix):

- switched to `tryGet` / `tryGetChildren`;
- treats `ZNONODE` as "removed" (status `Removing`, or the task skipped).

The fix:

- is present from **25.10**;
- was backported to **25.8 LTS** (present in 25.8.33.6);
- is absent from 25.6 – 25.9 initial releases and from **25.5**.

Every release ClickHouse still supports has it. 25.5 is out of support and will not get
it.

Master `5252bd2` still has the same fill logic. The remaining throwing calls:

- `getChildren(ddl_zookeeper_path)` on the queue root, which exists;
- `exists(…)` probes, which do not throw on a missing node;
- `throw` for errors other than `ZOK` / `ZNONODE`, which is correct.

## Phase 0: verify

1. **Repeat the probe on 26.3 LTS and on `head`** (docker images, a cluster of two with
   Keeper). Set `distributed_ddl.max_tasks_in_queue` to 100 and
   `distributed_ddl.cleanup_delay_period` to 1, so the cleanup starts early and often;
   check the setting names in the server config reference of the release. Load:
   - 4–6 parallel clients, each 500 times
     `CREATE TABLE IF NOT EXISTS db.t_<client>_<i> ON CLUSTER c (x UInt8) ENGINE = Memory`
     followed by `DROP TABLE db.t_<client>_<i> ON CLUSTER c SYNC`;
   - one client looping `SELECT count() FROM system.distributed_ddl_queue` and counting
     errors by code.
2. **Expected:** no errors on 26.3 and `head`; the 25.5 run reproduces code 999.
3. **If errors appear on a supported release**, collect the failing path from the
   message and the release, and turn this file into a bug-fix statement. The likely
   place is a path that still throws between listing and reading (for example
   `task.entry.parse` of a partially written entry). The fix would mirror #86848, with an
   integration test in `tests/integration/test_system_ddl_worker_queue/` that runs the
   load above.

## Output

A short note to the user:

- **"Fixed by #86848 (25.10, backported to 25.8 LTS); 25.5 only."** Include the probe
  numbers per release.
- **Or** the bug-fix statement, if errors appear on a supported release.

The ModHouse side is not part of this task. After the confirmation it may read
`system.distributed_ddl_queue` again on releases with the fix (it gives the status per
host without parsing the entry format), and keep `system.zookeeper` for 25.5 until 25.5
leaves the matrix.
