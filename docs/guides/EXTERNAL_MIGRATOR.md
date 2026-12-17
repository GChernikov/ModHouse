# Use ModHouse with an external migrator

Keep your migrator: it owns the migration history and production deployment. ModHouse
keeps a snapshot of the resulting schema in Git, including the current contents of the
migrator's journal. Install the snapshot in a new database and let your migrator apply
only the changes after it.

[`examples/goose`](https://github.com/gchernikov/modhouse/tree/main/examples/goose) and `TestGooseBaseline` exercise three consecutive
merge requests, including one that changes only data.

## The contract

One commit holds `schema/`, `schema.lock` and `initial_data/` of the modules, all dumped
from the same database at the same migration boundary. Keep the source quiescent
(no concurrent DDL or writes to the selected tables) throughout the dump. Use an account that can
see all journal rows and columns (no row policies that filter the journal). Read limits
must permit the entire snapshot; journal reads force overflow errors instead of partial results.

```yaml
dump:
  database_var: CH_DB
  initial_data: [goose_db_version]
```

The journal's DDL is a normal schema object. Its rows, including every version,
timestamp and checksum the external migrator stores, are written to
`initial_data/goose_db_version.sql`. ModHouse has no knowledge of the journal schema.
This is an opt-in snapshot for small independent MergeTree tables on a single server
or ReplicatedMergeTree tables in a single replication group, not a data backup
(see [Configuration](../spec/CONFIG.md)). All journal replicas must be reachable and
identical at dump time; install and render restore the journal once with a full
replica quorum and verify its contents before starting streaming objects. An Atomic
cluster can have any number of shards; a Replicated database must have one shard.
Independent replication groups and independent per-node histories are not supported,
even when their rows agree. For a shared journal in an Atomic database, use a Keeper
path without `{shard}` and a replica name unique across the cluster, for example:

```sql
ENGINE = ReplicatedMergeTree(
    '/clickhouse/{cluster}/{database}/journal-{uuid}', '{shard}_{replica}'
)
```

ModHouse never changes the journal's replication layout automatically. Multi-shard
Replicated databases are excluded for now: their default engine creates separate
groups, and experimental shared groups can remain read-only after successful DDL.
Do not put sensitive data in the allowlist. For an unsupported journal or topology,
use the external migrator's normal bootstrap instead. `dump.exclude` still excludes
objects entirely; it must not overlap the initial-data list.

## Once: the first snapshot

1. Bring an isolated reference database to X with the external migrator.
2. `modhouse schema dump --module M` for every module.
3. Assign values to the generated variables in `vars`, and rename shared variables if
   necessary. Later dumps preserve names.
4. Install the snapshot in an empty database with `modhouse schema install`.
   Check that the migrator has no pending migrations, run `modhouse diff` against the
   reference and run the project's tests.
5. Commit the schema, lock and initial-data files together.

## Every merge request

```bash
# A: the BASE snapshot already carries its journal.
(cd "$BASE_WORKTREE" && modhouse --dsn "$A" schema install)
project-assert-pending "$A" "$BASE_WORKTREE" "$HEAD_WORKTREE"
project-migrate "$A" "$HEAD_WORKTREE"

# Author: refresh the HEAD files from A (including the moving journal).
(cd "$HEAD_WORKTREE" && modhouse --dsn "$A" schema dump --module M)

# CI: B is HEAD as committed, never dumped again from A.
(cd "$HEAD_WORKTREE" && modhouse --dsn "$B" schema install)
project-assert-no-pending "$B" "$HEAD_WORKTREE"
(cd "$HEAD_WORKTREE" && modhouse lint)
(cd "$HEAD_WORKTREE" && modhouse diff --source "$A" --target "$B")
(cd "$HEAD_WORKTREE" && modhouse --dsn "$B" test)
```

The project uses its migrator's own status and migration commands for the
`project-*` steps. No project script generates or restores the journal. Check the
expected applied migration versions/checksums as well as pending ones. A stale
journal may leave migrations pending even when `diff` reports equivalent schemas
(e.g. a DML-only migration). The project tests actual application data and backfills;
`diff` compares DDL only.

Use the same ClickHouse release and equivalent topology and variable values for A and B;
isolate streaming sources from production and from each other. A repeated full dump
from the same quiescent source preserves placeholders and deterministic journal rows.

## New environments

- New: `modhouse schema install` (or `modhouse schema render` and a SQL client), then run
  the external migrator. The journal is already initialized at the snapshot boundary.
- Existing: run only the external migrator; never load the snapshot onto an existing
  database. Compare its schema against a scratch database installed from the snapshot.

## Moving to the migrator of ModHouse later

Freeze the external migrator at X and bring all existing environments to X. Remove
`dump.initial_data` and the generated data artifacts (retain the journal's DDL while
its table exists). Verify the baseline, then run `adopt` once for each existing
environment. Do not register aliases or replay the old migration history. Subsequent
changes use ModHouse migrations; when no longer needed, drop the old journal in a
migration. See [Moving to ModHouse](MIGRATING.md).
