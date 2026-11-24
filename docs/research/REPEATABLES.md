# Repeatable migrations

Decided 2026-11-23: removed completely in stage M0, before v0.1.0. On 2026-11-24 the
error for a leftover `migrations/repeatable/` went too: nothing of them is left in the
code, and such a directory is ignored like any other. Whether they ever come
back is an open question ([roadmap](../ROADMAP.md), "Later"). This text keeps what they
were, why they went and what a return must solve. The code is in the history: commit
`cf5d536` still has all of it.

## What they were

A `.sql` file in `migrations/repeatable/` of a module, with no version, in the manner of
Flyway's `R__` files.

- Applied after the versioned migrations of the module, in name order, whenever the
  SHA-256 of the **raw file** differed from the recorded one. A new value of a `${VAR}`
  did not re-run a file.
- Meant for objects that can be recreated (`VIEW`, `DICTIONARY`, with `CREATE OR
  REPLACE`). The specification said they must not change table data, while DESIGN advised
  keeping reference data in them.
- A file that writes data (`INSERT`, `POPULATE`, a refreshable view, `CREATE TABLE … AS
  SELECT`) ran in the tail of the install, after the initiators.
- A fresh install ran them, unlike versioned migrations of a module with `schema/`.
- `adopt` recorded them without executing, unless `--apply-repeatables` or
  `adopt.apply_repeatables` was set.
- `rollback` did not revert them: they have no `Down`.

State, an append-only history:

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

The current checksum of `(module, name)` was the one of the row with the latest
`applied_at`. Config: `tables.repeatable_table`, `adopt.apply_repeatables`.

## Why they were removed

What they gave:

- a view or dictionary changed by editing one file, with no new migration repeating its
  whole DDL. This is what the removal really costs;
- reference data in a fresh install, which runs no migration of a module with `schema/`.

What they cost: a state table, a flag, two settings, branches in plan, install, adopt,
status, rollback, preflight and the rules. About 200 lines of dedicated functions and 158
mentions in 25 files of production code. No example in the repository used them, and no
project known to us does.

Behaviour on the real binary and ClickHouse 26.8 (2026-11-23):

| Case | Result |
|---|---|
| A row added to an `INSERT` of a repeatable | the file runs again: ids `1, 1, 2, 2, 3`; `validate` finds nothing, exit 0 |
| A repeatable replaces a view declared in `schema/` | `validate`, `install` and `verify` pass; only `check consistency` sees it |
| A `${VAR}` changes | the view keeps the old value, exit 0 (documented) |
| The file is deleted | the object stays in the database for good; `status` says `file removed` |

An identical `INSERT` into a `Replicated*` table hid the first defect: the server
deduplicated the block, so editing only a comment left the rows as they were.

Flyway has them as its standard mechanism for views and procedures, because it has no
desired state. modhouse has `schema/`, so a second source of truth for the same object
brought conflicts rather than convenience. Adding the feature after the release breaks
nobody; removing it after the release would.

## What replaces them

- **A view or dictionary:** the file in `schema/` plus a migration with `CREATE OR
  REPLACE`; `check consistency` proves that the two agree.
- **A small reference table:** a view over `VALUES` in `schema/`. It is in the lock and in
  a fresh install and cannot duplicate rows:

  ```sql
  CREATE VIEW ref_status AS
  SELECT * FROM VALUES('id UInt8, n String', (1, 'new'), (2, 'paid'));
  ```

  Probed in a `JOIN` on 25.5 and 26.10, without modhouse; stage M0 runs it through the
  whole cycle. It does not suit a large reference table.

## If they come back

Consider it only on a real need: projects that edit views so often that a migration per
change hurts, or reference data too large for a view. A return must settle:

1. **One source of truth.** An object is declared in `schema/` or in a repeatable, never
   both, and that is a project error. A better form may be no separate file at all: a
   policy that re-creates a view or dictionary of `schema/` when its canonical DDL
   changes.
2. **Data.** Either refused, or with a defined replace of the rows that cannot duplicate
   them and leaves no empty window for readers.
3. **Variables.** A changed value re-applies the file (the checksum of the substituted
   text), without storing secrets in the state.
4. **Removal.** What happens to the object when its file is deleted.
5. **`adopt`.** Recording a file without running it can hide a difference from the server.
6. **Interaction** with `install --to`, `rollback --last-run`, the tests of a migration
   and `topology.mode: replicated`, which were designed without them.
