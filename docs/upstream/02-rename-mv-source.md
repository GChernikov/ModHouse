# 02. `RENAME TABLE` of a materialized view's source loses data silently

Read [README.md](README.md) first. Kind of work: an issue that asks the maintainers to
choose the semantics, then a bug-fix PR. The issue comes first: the fix changes
user-visible behaviour, and ClickHouse people disagree about the right behaviour.

## The problem

```sql
CREATE TABLE s  (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE TABLE t1 (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE MATERIALIZED VIEW v TO t1 AS SELECT id FROM s;
RENAME TABLE s TO s_old;
INSERT INTO s_old VALUES (3);   -- (a)
CREATE TABLE s (id UInt64) ENGINE = MergeTree ORDER BY id;
INSERT INTO s VALUES (4);       -- (b)
SELECT * FROM t1;
```

| release | edge in `system.tables.dependencies_table` after the rename | (a) reaches `t1` | (b) reaches `t1` |
|---|---|---|---|
| 25.5, 26.3 LTS, 26.4 | stays on the name `s` | no | **yes** |
| 26.5 – head (26.10 probed by ModHouse, 26.5 / 26.8 / 26.9 in #124177) | moves to `s_old` | **no, silently** | no |

From 26.5 on, the state is inconsistent:

- the catalog says `s_old` fires `v`;
- `v`'s stored query still reads `default.s` (`as_select`, `SHOW CREATE`);
- an insert into `s_old` skips `v`, and so does an insert into the new `s`.

There is no error and no warning, only a log line at INFO level. Nothing reaches `t1`
from either table.

### Where it happens (master `5252bd2`)

- **`src/Interpreters/InterpreterRenameQuery.cpp`** (`executeToTables`):
  - for `EXCHANGE TABLES`, and for the exchange inside `CREATE OR REPLACE TABLE` /
    `REPLACE TABLE`, the source-view edges stay on the names: "source-side
    view-dependency edges must follow the name, not the data. The MV's stored
    `select_table_id` is not rewritten by the rename, so cross-swapping would orphan the
    MV. See #105021";
  - for a plain `RENAME TABLE a TO c`, the edges are re-keyed to the new name: "needed
    when the table is moved across databases — see
    `01155_rename_move_materialized_view`";
  - `setKeepSourceViewDependencies(true)` keeps them on the name. Only the rotation of
    system log tables uses it (#124217).
- **`src/Interpreters/InsertDependenciesBuilder.cpp`** (`observePath`): when the MV's
  `metadata->getSelectQuery().select_table_id` differs from the table inserted into, the
  view is skipped with `LOG_INFO` "Table '…' is not a source for view '…' anymore".
- **`StorageMaterializedView::renameInMemory`** renames the MV itself and its inner
  table; nothing rewrites the stored `SELECT` of an MV when its source is renamed.

### History

- **#98779** (merged 2026-05-08, in 26.5) fixed an assertion. As a side effect it made
  `RENAME` and `EXCHANGE` re-key source-view edges ("view dependencies being silently
  lost during `RENAME TABLE` or `EXCHANGE TABLES`").
- **#105021 → #105029** (2026-05-18): `EXCHANGE TABLES` keeps the edges at the name
  again (test `04240_exchange_tables_drops_mv_source_dependencies`).
  `CREATE OR REPLACE TABLE` was fixed the same way
  (`04235_create_or_replace_source_table_view_dependencies`).
- **#124177 → #124217** (2026-10-08): the server's own rotation of
  `system.query_log` (a `RENAME` to `query_log_N`) broke MVs over system logs on every
  release from 26.5. The fix keeps the edges at the name for the rotation only. Its
  author: "user `RENAME TABLE` is unchanged".
- **Test `04241_rename_table_mv_source_dependencies`** (on master) pins the current
  behaviour of user `RENAME TABLE` and calls it a bug. Its header says:
  - expected: `INSERT INTO c` after `RENAME TABLE a TO c` feeds the MV, "either because
    the MV's stored `SELECT … FROM a` is rewritten to `FROM c` atomically with the
    rename … or because the catalog refuses to rename a source table whose MV dependents
    would be orphaned";
  - "Update this reference when the latent bug is fixed";
  - that a new table `a` not firing the MV is "the one piece of defensive behavior the
    current state gets right".
- **#76303** (open, 2025-02): "`RENAME TABLE` does not rewrite view definitions".
  den-crane (a long-time ClickHouse expert) replied: "I use this behaviour as a
  feature. For a schema evolution. I just create a new table and swap the old and the
  new table." That is the 25.5 – 26.4 behaviour: the view stays bound to the name.
- **#124509** (open PR): `RENAME DATABASE` rewrites the references stored in views
  (closes #72380, #101830). It is the rewrite approach, for databases.
- **#122826** (open PR): refuse renaming the source of an *incremental* refreshable
  MV (#120082). It is the refusal approach, for one kind of view.

### Why it matters

- **A common migration pattern breaks.** "Build `s_new`, then
  `RENAME TABLE s TO s_old, s_new TO s`" is the two-statement form of what `EXCHANGE`
  does, and many tools and people use it (`EXCHANGE` needs an Atomic database and was
  itself broken in 26.5).
  - On 25.5 – 26.4 the MV keeps firing on `s`.
  - On 26.5+ it fires on nothing, and the target silently stops growing. Inserts into
    `s` succeed, and nothing reports the loss.
- **The pattern is inconsistent across statements.** `EXCHANGE`, `CREATE OR REPLACE`,
  `REPLACE` and system-log rotation bind the edge to the name; only plain `RENAME`
  moves it.

ModHouse refuses `RENAME` of an MV source in migrations (rule `rename_of_view_source`),
but ClickHouse users at large do not have that rule.

## Phase 0: review the statement

1. **Reproduce on `head` and on the latest 26.8 LTS** with the SQL above and with
   `04241`. Record `dependencies_table` of `s` and `s_old`, `as_select` of `v`, and
   `count()` of `t1` after (a) and (b).
2. **Check for new events since 2026-11-11:** whether #124509 or #122826 were merged,
   whether a maintainer commented on #76303, and whether a PR touches `04241`.
3. **Find why plain `RENAME` re-keys.** Read #98779's discussion, and run
   `01155_rename_move_materialized_view` with re-keying disabled. The comment in
   `InterpreterRenameQuery.cpp` claims 01155 needs it. The header of 04241 says 01155
   passes because `RENAME DATABASE` rewrites `select_table_id` first. Settle which is
   true: it decides whether option B below breaks 01155.
4. **Check how `select_table_id` is compared.** `StorageID::operator==` may compare by
   UUID when both sides have one: does an MV in an Atomic database store its source with
   a UUID? If it does, the mismatch in `observePath` is between a name-only and a UUID
   id, and the fix may be in the comparison.
5. **Write the review note:** which options below are still open, which one to propose,
   and what changes in the references of existing tests.

## The options (for the issue)

| | Behaviour after `RENAME TABLE a TO c` | Pros | Cons |
|---|---|---|---|
| **B. Bind to the name** (restore ≤ 26.4): re-key a source-view edge only when the view's stored `select_table_id` equals the new id; otherwise keep it on the old name | `c` fires nothing; a new `a` fires the MV | Same rule as `EXCHANGE`, `CREATE OR REPLACE`, system-log rotation; the rename-swap pattern works again; small, backportable; the catalog never disagrees with the stored query (invariant below) | The view "latches" onto a new, unrelated table of the old name, which 04241 calls defensive behaviour worth keeping |
| **A. Rewrite the MV's stored query** to `FROM c`, atomically with the rename (the #124509 approach for tables) | `c` fires the MV | Matches what other databases do (#76303) | Breaks the rename-swap pattern the other way (the view follows `s_old`); large; touches every stored view kind; not a backport |
| **C. Refuse** the rename of a table that is the source of an MV (code 630 `HAVE_DEPENDENT_OBJECTS`), unless a setting allows it | error | No silent loss | Breaks the rename-swap pattern under the default settings; needs a setting and a changelog entry as "Backward Incompatible Change" |
| **D. Minimum: make it loud.** Log the skip in `observePath` at WARNING, add a ProfileEvent (`MaterializedViewSkippedStaleSource` or similar), and show the inconsistency in `system.tables` | as today | Nothing breaks | Does not fix the loss |

**The proposal (pending Phase 0): B as the bug fix, plus D.** The invariant to state in
the issue and in code comments:

> A source-view edge is keyed by the table the MV's stored query reads (`select_table_id`),
> never by where the data moved. Every DDL keeps the two equal.

Under that invariant:

- `EXCHANGE`, `CREATE OR REPLACE` and log rotation are already correct;
- `RENAME DATABASE` with #124509 rewrites the query, so the edge follows it;
- plain `RENAME TABLE` keeps the edge on the name.

Option A can still come later, as an explicit statement or setting (for example
`RENAME TABLE … WITH DEPENDENT VIEWS`), not as a silent change of the default.

The issue presents A, B, C and D neutrally with the evidence (versions table, #76303
comment, 04241 header, #124217 author's note) and states the proposal. It asks the
maintainers to choose before the PR is final.

## Phase 1: the PR (option B + D, unless the maintainers chose otherwise)

### Code

- **`InterpreterRenameQuery::executeToTables`**, non-exchange branch:
  - take the source-view dependencies of `from_table_id` as today;
  - after the rename, re-add to `to_table_id` only the views whose stored
    `select_table_id` equals `to_table_id` (after any rewrite the same query did, for
    example a database rename);
  - give the others back to `from_table_id`.

  Decide in Phase 0 whether this is simply `keep_source_view_dependencies = true` for
  user renames, or a per-view check.
- **`InsertDependenciesBuilder::observePath`:** raise the skip from `LOG_INFO` to
  `LOG_WARNING` and add a ProfileEvent. A skip can still happen legitimately after
  `ALTER … MODIFY QUERY` with `allow_experimental_alter_materialized_view_structure`;
  keep the message text.
- **Replicated databases:** a `RENAME` in a `Replicated` database goes through
  `tryEnqueueReplicatedDDL`. Check that every replica ends with the same edges (an
  integration test if the stateless runner cannot show it; the "Replicated database"
  run mode of the stateless tests runs the same `.sql` there).

### Tests

- **Update `04241_rename_table_mv_source_dependencies`**: deps of `c` `[]`, deps of the
  new `a` `['mv']`, insert into the new `a` reaches `dst`. Rewrite its header: the
  behaviour is now intended.
- **A new test for the swap pattern**: `RENAME TABLE s TO s_old, s_new TO s` (one
  statement) and the same as two statements. Inserts into `s` reach the MV; inserts
  into `s_old` do not; `dependencies_table` is `['mv']` on `s` only.
- **The same for an MV in another database** than its source, and for a `FileLog` or
  `Kafka` source: streams resolve their views with
  `DatabaseCatalog::getReadyDependentViews`, so an edge on the wrong table also stops a
  stream from being consumed. FileLog needs a `.sh` test with `user_files`; see
  `02024_storage_filelog_mv.sh`.
- **Must still pass:**
  - `01155_rename_move_materialized_view`;
  - `04235_…`, `04240_…`;
  - `04141_mv_view_dependencies_rename_database`;
  - `00634_rename_view`, `00942_mv_rename_table`,
    `00943_mv_rename_without_inner_table`;
  - every test of #124217.

### Changelog entry (draft)

Category: Bug Fix (user-visible misbehavior in an official stable release).

> Fixed materialized views silently losing every insert after `RENAME TABLE` of their
> source table, a regression of 26.5. A view stays bound to the name its query reads, as
> it was before 26.5 and as it is with `EXCHANGE TABLES` and `CREATE OR REPLACE TABLE`:
> after `RENAME TABLE s TO s_old, s_new TO s` the view fires on inserts into the new
> `s`. A view skipped because its query reads another table is now logged as a warning
> and counted in the `<event>` profile event.

Backports: to every supported release from 26.5 on (26.8 LTS and the stable releases).
Name them in the PR description; the maintainers set the labels.

## Out of scope

- Rewriting stored view queries on `RENAME TABLE` (option A).
- Plain views (they fail loudly with `UNKNOWN_TABLE` after a rename, #76303).
- Refreshable MVs: #122826 handles the incremental ones. A plain RMV re-resolves its
  query on every refresh.
