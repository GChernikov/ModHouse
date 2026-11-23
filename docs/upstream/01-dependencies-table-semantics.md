# 01. `system.tables.dependencies_table`: keep "what an insert fires", expose the rest typed

Read [README.md](README.md) first. Kind of work:

- **step A** — a review comment on the open PR #92472 (urgent, the PR is close to
  merge);
- **step B** — an RFC issue for a typed dependency table;
- code only after maintainers answer step B.

## The problem

### What the column means today

`system.tables.dependencies_database` / `dependencies_table` of a table list the
**materialized views an `INSERT` into that table fires**:

- the MVs whose `SELECT … FROM` names the table;
- not the right-hand tables of their `JOIN`s;
- not plain views, dictionaries or refreshable MVs.

The column comes from `DatabaseCatalog::getDependentViews` (the "view dependencies"
graph the insert path uses), via `StorageSystemTables.cpp`
(`TablesBlockSource`, the `dependencies_*` columns). Its own description says
"Table dependencies (materialized views the current table)".

Probed on 24.8, 25.3, 25.8 and 26.10, model below:

| relationship | in `dependencies_table` today |
|---|---|
| MV `FROM` table → MV | yes, on the source table |
| MV `JOIN` right-hand table → MV | **no** |
| MV chain (MV reads another MV's target) | yes, as source → MV |
| plain view → its tables | **no** |
| dictionary → source; table `DEFAULT dictGet` → dictionary | no (they are in `loading_dependencies_*`) |
| view / MV with `dictGet` / `dictionary()` | no |
| RMV → its tables, RMV `DEPENDS ON` | no |
| Distributed / Merge / Buffer → underlying tables | no |
| MV → its `TO` target | no (`target_database` / `target_table` from 26.8) |

The order of the array is not stable (it changes after a restart); consumers sort it.

### Who relies on that meaning

Tools that need to know what an insert triggers:

- migration tools;
- data lineage;
- "is it safe to drop / change this table".

modhouse reads the column into the `fires_on` edges of an MV (Go,
`internal/ddl/catalog.go` `FiresOn` and `internal/ddl/graph.go` `ReadGraph`). It does
not filter by the engine of the dependent: every name in the array becomes "this object
fires on that table". The edges are used for:

- **`schema.lock`**, the committed record of the schema. A lock written on one release
  must match on another (cross-version CI).
- **The diff of two installs.** An MV that fires on different tables after an upgrade
  is reported even when its DDL is equal.
- **Rule `one_view_per_stream`.** A streaming table (Kafka, FileLog, S3Queue, …) starts
  consuming as soon as its *first* view is ready, so later views miss what was read.
  modhouse refuses a stream with more than one view and counts the views from these
  edges.

### What PR #92472 changes

PR #92472 "Show views in dependencies in `system.tables`" (open, AI review approved on
2026-11-02, waiting for a maintainer; closes #67601):

- **It adds a second, display-only graph of plain views.**
  `StorageSystemTables.cpp` switches from `getDependentViews` to a new
  `getAllDependentViews`, commented "Materialized views for triggering, plain views for
  display only".
- **The column description becomes** "Table dependencies (views, both regular and
  materialized)".
- **Its test `03760_view_in_system_tables` expects** `['mview1','view1','view2']` on a
  source table, which mixes an MV and plain views in one array.

After it, a consumer cannot tell from the column which dependents fire. For modhouse
concretely:

- **False `fires_on` edges for plain views.** A plain view over a Kafka table would
  count as a second view of the stream, so `one_view_per_stream` refuses a valid schema.
- **Locks no longer match across releases.** A lock written on 26.10 does not match on
  the first release with the PR (every plain view gains `fires_on` edges).

The extra edges themselves are welcome: view → table is one of the gaps modhouse fills
with probes today. The problem is only that they share a column that had a narrower
meaning.

The PR's changelog category is "Improvement", which does not flag a change of meaning of
an existing column. modhouse filters by engine on its side since 2026-11-11 (`fires_on`
only from dependents with engine `MaterializedView`, `internal/ddl/catalog.go`
`firesOn`), so the PR no longer breaks modhouse. The comment is for the other consumers
of the column; it asks for the least: a changelog note. The approved text is in
[drafts/01-92472-review-comment.md](drafts/01-92472-review-comment.md).

## Step A: the review comment on #92472

### Phase 0 (review the statement)

1. **Check that the PR is still open** and what its latest diff does to
   `StorageSystemTables.cpp` and to the column description. If it was merged, step A
   becomes a follow-up issue: "`dependencies_table` changed meaning in <release>",
   proposing the same split, with `Backward Incompatible Change` in the changelog.
2. **Check what `getAllDependentViews` contains** in the PR:
   - plain views only, or also MV `JOIN` tables?
   - dictionaries via `dictGet` in a plain view?
   - parameterised views?

   The tests of the PR list the cases (`05233_plain_view_dependencies_all_table_carriers`,
   `05453_plain_view_dependencies_parameterized_view_call`, …).
3. **Check whether any code inside ClickHouse reads the column.** Grep for
   `dependencies_table` in `programs/server/schema.html` (the `/schema` page of 26.6
   builds its graph from these columns), the docs and tests. Also check whether any
   test asserts the old meaning.
4. **Read the review history** (43 comments): was the column choice discussed, and
   were separate columns proposed and declined?

Output: the facts above and a recommendation, to the user.

### The comment to propose

The comment is respectful, short, and starts by supporting the feature. It asks for the
least that helps every consumer:

1. **Announce the change of meaning** in the changelog ("Backward Incompatible Change", or
   an explicit sentence in the entry), so tools learn about it from the release notes and
   not from a broken migration.
2. **Optionally, keep the old meaning:** plain views in separate columns. Mention it
   without insisting: the PR has been in review since 2025-12, and its edges are wanted.

Evidence to include:

- the one-line description of the column before and after;
- a 6-line SQL repro of the ambiguity (a plain view and an MV on the same table, both
  listed);
- the use case: tools need "what does an insert into this table fire", and
  `getDependentViews` is exactly that set.

Do not mention modhouse: it no longer depends on the outcome.

## Step B: RFC issue, a typed dependency table

### Why

The server already computes three graphs (`src/Interpreters/DatabaseCatalog.*`,
`src/Databases/DDLDependencyVisitor.cpp`, `DDLLoadingDependencyVisitor.cpp`):

- **referential:** what an object reads, enforced on `DROP` / `RENAME` /
  `DETACH PERMANENTLY` with `check_referential_table_dependencies = 1` (code 630
  `HAVE_DEPENDENT_OBJECTS`);
- **loading:** what must be loaded first;
- **view:** what an insert fires.

Only the loading and view graphs reach SQL, and only as untyped arrays. To get the
referential graph a tool has to either:

- probe it, by trying a `DROP` and catching code 630, which needs a scratch copy of the
  schema; or
- parse the DDL itself.

Users ask for the graph:

- #36260 (all MVs connected to a table);
- #67601 (views in dependencies);
- #34343 (topological sort, for backup and restore);
- #117784 (`--dump-schema` in dependency order).

The `/schema` page of the server (26.6) draws its graph from the same incomplete
columns.

### What the issue proposes

A system table with one row per edge, for example `system.table_dependencies`. Names are
for the maintainers to choose:

| column | meaning |
|---|---|
| `database`, `table` | the dependent object |
| `dependency_database`, `dependency_table` | the object it depends on |
| `kind` | `Enum`: `select` (read by the `SELECT` of a view / MV / RMV, `JOIN` and subqueries included), `trigger` (an insert into the dependency fires the MV: today's `dependencies_table`), `target` (an MV / RMV writes into it), `dictionary_source`, `dict_get` (`dictGet*` / `dictHas` / `joinGet` / `dictionary()` anywhere, also in `DEFAULT`), `refresh_depends_on` (RMV `DEPENDS ON`), `engine_argument` (`Distributed`, `Merge`, `Buffer`, `Alias`, `Dictionary` engine), `as_table` (`CREATE … AS t`) |
| `graph` | which internal graph holds it: `referential` / `loading` / `view` |
| `enforced_on_drop` | whether `DROP` refuses because of it (with the current settings) |

The issue must also cover:

- **Grants.** On master the `dependencies_*` arrays are filtered by grants
  (`StorageSystemTables.cpp`, test `05055_…`). The new table should do the same, and
  document that a missing edge may be a missing grant.
- **Not tracked today**, said explicitly (SOURCE_INSIGHTS of modhouse, from
  `DDLDependencyVisitor.cpp`):
  - `Merge` / `merge()`;
  - RMV `DEPENDS ON` in the referential graph;
  - SQL UDFs;
  - bodies with a `{db:Identifier}` parameter;
  - `Distributed` with a remote shard;
  - `dictGet` with a non-literal constant name (`concat('d_', 'a')` is accepted and
    recorded nowhere).

  The issue asks which of these should become edges.
- **Relation to #92472:** the `select` kind of a plain view is what that PR tracks.
  Rows of kind `trigger` are exactly `getDependentViews`.

### Phase 0 (review the statement)

1. **Verify each "not tracked" claim** on `head` (docker image) with the model below:
   for each relationship, which internal graph has it. The `DROP` probe with
   `check_referential_table_dependencies = 1` shows the referential graph from SQL.
2. **Search again for an existing issue** (keywords: "dependency graph",
   "referential dependencies", "lineage", "table_dependencies") and comment there
   instead of opening a duplicate.
3. **Estimate the implementation** by reading `DatabaseCatalog` (the three graphs and
   their locks) and `StorageSystemTables.cpp`: is it a new `IStorageSystemOneBlock`
   that walks the graphs under the catalog's mutex? That size goes into the issue as
   "willing to implement".

## Model for probes

Databases `m`; the client needs `allow_experimental_refreshable_materialized_view = 1`
on old releases only. Every statement was accepted on 24.8, 25.3, 25.8 and 26.10.

```sql
CREATE DATABASE m;
CREATE TABLE m.t_src (id UInt64, k String, v Float64) ENGINE = MergeTree ORDER BY id;
CREATE TABLE m.t_dict_src (id UInt64, name String) ENGINE = MergeTree ORDER BY id;
CREATE DICTIONARY m.dict_t (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'm' TABLE 't_dict_src')) LIFETIME(0) LAYOUT(HASHED());
CREATE VIEW m.v_dict_src AS SELECT id, upper(name) AS name FROM m.t_dict_src;
CREATE DICTIONARY m.dict_v (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'm' TABLE 'v_dict_src')) LIFETIME(0) LAYOUT(FLAT());
CREATE DICTIONARY m.dict_q (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(QUERY 'SELECT id, name FROM m.t_dict_src')) LIFETIME(0) LAYOUT(HASHED());
CREATE TABLE m.t_default (id UInt64, name String DEFAULT dictGet('m.dict_t', 'name', id)) ENGINE = MergeTree ORDER BY id;
CREATE VIEW m.v1 AS SELECT id, k FROM m.t_src;
CREATE VIEW m.v2 AS SELECT id FROM m.v1 WHERE id > 0;
CREATE VIEW m.v_dictget AS SELECT id, dictGet('m.dict_v', 'name', id) AS n FROM m.t_src;
CREATE VIEW m.v_dictfn AS SELECT * FROM dictionary('m.dict_t');
CREATE VIEW m.pv AS SELECT id, k FROM m.t_src WHERE id = {p:UInt64};
CREATE TABLE m.t_mv_target (id UInt64, k String) ENGINE = MergeTree ORDER BY id;
CREATE MATERIALIZED VIEW m.mv_to TO m.t_mv_target AS SELECT id, k FROM m.t_src;
CREATE MATERIALIZED VIEW m.mv_inner ENGINE = MergeTree ORDER BY id AS SELECT id, v FROM m.t_src;
CREATE TABLE m.t_mv_chain_target (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE MATERIALIZED VIEW m.mv_chain TO m.t_mv_chain_target AS SELECT id FROM m.t_mv_target;
CREATE MATERIALIZED VIEW m.mv_join TO m.t_mv_target AS SELECT s.id AS id, d.name AS k FROM m.t_src AS s INNER JOIN m.t_dict_src AS d ON s.id = d.id;
CREATE TABLE m.t_rmv_a (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE TABLE m.t_rmv_b (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE MATERIALIZED VIEW m.rmv_a REFRESH EVERY 1 HOUR TO m.t_rmv_a AS SELECT id FROM m.t_src;
CREATE MATERIALIZED VIEW m.rmv_b REFRESH EVERY 1 HOUR DEPENDS ON m.rmv_a TO m.t_rmv_b AS SELECT id FROM m.t_rmv_a;
CREATE TABLE m.k_kafka (id UInt64, k String) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:9092', kafka_topic_list = 'probe', kafka_group_name = 'probe', kafka_format = 'JSONEachRow';
CREATE TABLE m.t_dist AS m.t_src ENGINE = Distributed('{cluster}', 'm', 't_src', rand());  -- needs a cluster and macros
CREATE TABLE m.t_merge AS m.t_src ENGINE = Merge('m', '^t_src$');
CREATE TABLE m.t_buf AS m.t_src ENGINE = Buffer('m', 't_src', 1, 10, 100, 10000, 1000000, 10000000, 100000000);
CREATE FUNCTION m_udf_double AS (x) -> x * 2;
CREATE VIEW m.v_udf AS SELECT m_udf_double(id) AS d FROM m.t_src;
```

Read the graphs:

```sql
SELECT name, engine,
  arraySort(arrayZip(dependencies_database, dependencies_table)) AS deps,
  arraySort(arrayZip(loading_dependencies_database, loading_dependencies_table)) AS load_deps
FROM system.tables WHERE database = 'm' ORDER BY name;
-- referential: try to drop each table with the check on, expect 630 where a dependent exists
SET check_referential_table_dependencies = 1;
DROP TABLE m.t_dict_src;  -- 630 expected (dictionaries, mv_join)
```

## Acceptance

- **Step A:** the user approved the comment text, and it is posted on #92472 (or on a
  follow-up issue if the PR is merged).
- **Step B:** the user approved the issue text and it is opened. The facts in it were
  probed on `head` and on the latest LTS, with the probe output attached.
- **No code before maintainers answer step B.** If they agree, Phase 1 is a separate
  statement written from their answer.
