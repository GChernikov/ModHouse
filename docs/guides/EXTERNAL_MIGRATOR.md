# Use ModHouse with an external migrator

Keep your migrator: it owns the history of migrations, its journal and the production
deployment. ModHouse keeps the schema that history gives, as a snapshot in Git, and
installs, renders, lints, tests and compares it. A new database (a merge request, a test
environment) starts from the snapshot instead of the whole history, and the migrator
applies only what came after it.

[`examples/goose`](https://github.com/gchernikov/modhouse/tree/main/examples/goose) does this with goose; its test,
`TestGooseBaseline`, runs every step below.

## The contract

One commit holds, for the same version X of the migrator:

1. the snapshot of ModHouse: `schema/` and `schema.lock` of the modules, dumped from a
   database at X;
2. the **baseline** of the migrator at X: what its journal holds at X, written by a script
   of the project (for goose, the applied versions; for a migrator with checksums or a
   list of applied migrations, those);
3. if the later migrations or the tests need it, the reference data, loaded by the
   project.

The migrator never appears in `schema.lock`, and ModHouse writes no journal of its own
(`schema install`). Its journal is excluded on both sides:

```yaml
dump:
  database_var: CH_DB
  exclude: [goose_db_version]   # dumped by nobody, compared by nobody
```

If the migrator cannot be told its journal reliably (all applied versions, their
checksums, their order), this fast start is not for it: run its whole history.

## Once: the first snapshot

1. Bring an isolated reference database to X with the migrator, with no other DDL
   meanwhile.
2. `modhouse schema dump --module M` for every module, and the baseline of X from the
   same state.
3. Give the variables of the dump values in `vars`; rename them where several objects
   share one (a broker, a topic prefix): the next dump keeps what you write.
4. Prove it: `modhouse schema install` into an empty database, restore the baseline, the
   migrator has nothing pending, `modhouse diff` against the reference, `modhouse test`.
5. Commit the snapshot, the baseline and the scripts together.

## Every merge request

The migrations of the merge request change the snapshot of BASE (the commit it merges
into):

```bash
# A: the schema of BASE, upgraded by the new migrations only.
(cd "$BASE_WORKTREE" && modhouse --dsn "$A" schema install)
project-restore-baseline "$A" "$BASE_WORKTREE"
project-assert-pending "$A" "$BASE_WORKTREE" "$HEAD_WORKTREE"   # exactly the new ones
project-migrate "$A" "$HEAD_WORKTREE"

# The author: the snapshot and the baseline of HEAD, dumped from A over the files of HEAD.
(cd "$HEAD_WORKTREE" && modhouse --dsn "$A" schema dump --module M)

# CI: B is HEAD as committed, never dumped again from A.
(cd "$HEAD_WORKTREE" && modhouse --dsn "$B" schema install)
project-restore-baseline "$B" "$HEAD_WORKTREE"
project-assert-no-pending "$B" "$HEAD_WORKTREE"
(cd "$HEAD_WORKTREE" && modhouse lint)
(cd "$HEAD_WORKTREE" && modhouse diff --source "$A" --target "$B")
(cd "$HEAD_WORKTREE" && modhouse --dsn "$B" test)
```

`project-*` are the scripts of the project, not commands of ModHouse. A snapshot the
author forgot to dump again differs from A: `diff` exits 2. The two databases need the
same release of ClickHouse, the same topology and equivalent values of `vars`; isolate
their Kafka topics and dictionary sources from production and from each other. `diff`
compares the DDL: the data, backfills and the effects of the DML of the migrations are
for the tests of the project.

Dumped again from A into HEAD, the files of unchanged objects stay byte for byte. A changed
one is written anew and keeps your variables in settings, engine arguments, dictionary
sources and the TTL; one you wrote elsewhere (a value in a query) refuses the dump: write
the new SQL into that file, with the variable, and dump again.

## New environments

- A new database: `modhouse schema install` (or `modhouse schema render` and a SQL
  client), check it, restore the baseline of the commit, then run the migrator: at the
  commit it has nothing to do, at a later release it applies the new migrations.
- An existing database is upgraded by the migrator, never installed over. To check it
  against the snapshot, install the snapshot into a scratch database and `diff` them.

## Moving to the migrator of ModHouse later

Freeze the migrator at a version X, bring every environment to X, and adopt the snapshot
as a baseline: [Moving to ModHouse](MIGRATING.md).
