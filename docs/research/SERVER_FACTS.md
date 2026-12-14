# What ClickHouse tells ModHouse: facts of the server

The facts ModHouse rests on, by topic: what the server exposes, probed from the outside on
the releases of the matrix, and what its source says (read at one commit, probed where a
stage used it). A section keeps the date of its research and the stage it served; a
remaining guess is in [GUESSES.md](GUESSES.md). Code and tests cite a section by its title.

1. [Method](#1-method)
2. [Dependencies: what the catalog tells](#2-dependencies-what-the-catalog-tells)
3. [The text of DDL: validation, formatting, macros](#3-the-text-of-ddl-validation-formatting-macros)
4. [Applying DDL and data flows](#4-applying-ddl-and-data-flows)
5. [Clusters, replication, Keeper](#5-clusters-replication-keeper)
6. [Releases and tests](#6-releases-and-tests)
7. [Defects of ModHouse found in the source](#7-defects-of-modhouse-found-in-the-source)
8. [Not verified](#8-not-verified)

## 1. Method

### The question of the probes (2026-11-04/05)

The question: can the server be the oracle for ModHouse in place of its own guesses? Then
ModHouse guessed in three places:

- it orders objects alphabetically within a phase;
- it regex-parses `EXPLAIN QUERY TREE` text to find view/MV dependencies (`internal/ddl/deps.go`);
- it hashes normalised `SHOW CREATE` output (`internal/ddl/normalise.go`).

### The probes of 2026-11-04/05: setup

Four single-node containers ran from `clickhouse/clickhouse-server:<tag>`:

| tag    | `version()`  |
|--------|--------------|
| 24.8   | 24.8.14.39   |
| 25.3   | 25.3.14.14   |
| 25.8   | 25.8.33.6    |
| latest | 26.10.3.7    |

Each container ran like this:

```
docker run -d --name chprobe-<v> -p 491xx:9000 -p 492xx:8123 -e CLICKHOUSE_SKIP_USER_SETUP=1 \
  -v .../config.d/probe.xml:/etc/clickhouse-server/config.d/probe.xml \
  -v .../users.d/probe.xml:/etc/clickhouse-server/users.d/probe.xml clickhouse/clickhouse-server:<v>
```

`config.d/probe.xml` holds three things:

- macros `cluster=probe_cluster`, `shard=01`, `replica=r1`;
- a one-shard `remote_servers.probe_cluster` pointing at localhost;
- an embedded keeper on 9181, used as `zookeeper`.

Later it also got `<display_secrets_in_show_and_select>1</display_secrets_in_show_and_select>`, which needs a restart. `users.d/probe.xml` gives `default` the `access_management`, `named_collection_control`, `show_named_collections` and `show_named_collections_secrets` permissions.

Statements ran one at a time with `docker exec chprobe-<v> clickhouse-client [--setting=..] -q "<stmt>"`. Probes were tagged with `--log_comment probe:<tag>` and found again in `system.query_log` after `SYSTEM FLUSH LOGS`. Every container has been removed since.

#### Model (database `m`), created in this order on every version

The client ran with `--allow_experimental_refreshable_materialized_view=1`, which 24.8 needs.

```sql
CREATE DATABASE IF NOT EXISTS m;
CREATE TABLE m.t_src (id UInt64, k String, v Float64) ENGINE = MergeTree ORDER BY id;
CREATE TABLE m.t_dict_src (id UInt64, name String) ENGINE = MergeTree ORDER BY id;
CREATE DICTIONARY m.dict_t (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'm' TABLE 't_dict_src')) LIFETIME(0) LAYOUT(HASHED());
CREATE VIEW m.v_dict_src AS SELECT id, upper(name) AS name FROM m.t_dict_src;
CREATE DICTIONARY m.dict_v (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'm' TABLE 'v_dict_src')) LIFETIME(0) LAYOUT(FLAT());
CREATE DICTIONARY m.dict_secret (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'm' TABLE 't_dict_src' USER 'default' PASSWORD 'secretpw')) LIFETIME(0) LAYOUT(HASHED());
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
CREATE VIEW m.v_noanalyzer AS SELECT id FROM m.v1 SETTINGS allow_experimental_analyzer = 0;
CREATE TABLE m.k_kafka (id UInt64, k String) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:9092', kafka_topic_list = 'probe', kafka_group_name = 'probe', kafka_format = 'JSONEachRow';
CREATE TABLE m.t_dist AS m.t_src ENGINE = Distributed('{cluster}', 'm', 't_src', rand());
CREATE TABLE m.t_repl (id UInt64, n Nested(a UInt8, b String), lc LowCardinality(String), t DateTime64(3, 'UTC')) ENGINE = ReplicatedMergeTree('/clickhouse/tables/{shard}/m/t_repl', '{replica}') ORDER BY id;
CREATE FUNCTION m_udf_double AS (x) -> x * 2;
CREATE VIEW m.v_udf AS SELECT m_udf_double(id) AS d FROM m.t_src;
CREATE NAMED COLLECTION nc_probe AS url = 'http://localhost:1/x.csv', format = 'CSV';
CREATE NAMED COLLECTION nc_secret AS host = 'h', password = 'ncsecret';
CREATE TABLE m.t_url_nc (id UInt64) ENGINE = URL(nc_probe);
CREATE TABLE m.t_mysql (id UInt64) ENGINE = MySQL('localhost:3306', 'db', 'tbl', 'user', 'mysqlsecret');
CREATE VIEW m.v_tf AS SELECT number FROM numbers(10);
-- added later for type-printing tests:
CREATE TABLE m.t_types (id UInt64, tp Tuple(a UInt8, b Array(Tuple(c String, d Nullable(Int32)))), mp Map(String, Tuple(x UInt8, y String)), j Nested(p UInt8, q String)) ENGINE = MergeTree ORDER BY id;
CREATE TABLE m.t_nested0 (id UInt64, j Nested(p UInt8, q String)) ENGINE = MergeTree ORDER BY id;  -- with --flatten_nested=0
```

Every statement succeeded on all four versions. Two side findings came out of the first attempt:

- **The Kafka engine table creates without a broker** on every version.
- **`CREATE VIEW ... AS SELECT * FROM dictionary('m.dict_t')` loads the dictionary during CREATE.** In the first attempt `dict_t` had a wrong `PASSWORD`, and the CREATE VIEW failed with `Code: 516 Authentication failed` from the dictionary source on every version. So creating a view can depend on a dictionary source actually working.
- A named collection holding a key that the consumer does not know (`password` on `URL(nc)`) fails at CREATE TABLE with code 36. That is not a dependency fact.

### Reading the source (2026-11-08/09)

Research of 2026-11-08/09, reading only. The source is ClickHouse/ClickHouse master at
`6b96986` (2026-11-08), shallow clone without submodules. No server was run: every item
of the sections "What the source says …" and of section 7 is **not verified by a probe**
unless it says otherwise; the probes belong to the stage that uses the item
([ROADMAP.md](../ROADMAP.md), H10–H14). Items marked *checked* were compared with
ModHouse's code or ClickHouse's source during the research. Section 7 was probed and
fixed in H10 (2026-11-09): the probes are in "The probes of H10" (section 2), the outcome
in its Status column and in [GUESSES.md](GUESSES.md) #50–55.

The question: what does the source of ClickHouse tell a migration tool about working with
the server — beyond the probes, which saw behaviour from the outside. The rule of the
research: no reliance on internals that may change (classes, private functions). The source is read to learn guarantees; every insight is expressed
through a surface a user sees — a statement, a setting, a system table, a SQL function,
`clickhouse-format` / `clickhouse-local`, documented behaviour, or behaviour pinned by a
stateless or integration test (a test is a contract signal). References are to the
source tree at that commit; versions come from `CHANGELOG.md`, `docs/changelogs/` and
the settings history.

Status of an item against the probes: **new**, **refines**, **contradicts**.

## 2. Dependencies: what the catalog tells

### Q1. Structured dependency columns in `system.tables`

Columns whose names match `%depend%` or `%refer%` are the same on all four versions:
`dependencies_database`, `dependencies_table`, `loading_dependencies_database`,
`loading_dependencies_table`, `loading_dependent_database`, `loading_dependent_table`
(all `Array(String)`). No version has a referential-dependency column.

Other relevant columns, by version:

| column | 24.8 | 25.3 | 25.8 | 26.10 |
|---|---|---|---|---|
| `as_select`, `create_table_query`, `engine_full` | yes | yes | yes | yes |
| `parameterized_view_parameters` (e.g. `[('p','UInt64')]` for `pv`) | - | - | yes | yes |
| `definer` | - | - | yes | yes |
| `target_database`, `target_table` (MV/RMV target, incl. `.inner_id.<uuid>`) | - | - | - | yes |

```sql
SELECT name, engine,
  arrayZip(dependencies_database, dependencies_table) AS deps,
  arrayZip(loading_dependencies_database, loading_dependencies_table) AS load_deps,
  arrayZip(loading_dependent_database, loading_dependent_table) AS load_dependents
FROM system.tables WHERE database = 'm' ORDER BY name FORMAT TSV
```

Output on 24.8, with rows that are empty everywhere left out:

```
dict_q      Dictionary  []  [('m','t_dict_src')]  []
dict_secret Dictionary  []  [('m','t_dict_src')]  []
dict_t      Dictionary  []  [('m','t_dict_src')]  [('m','t_default')]
dict_v      Dictionary  []  [('m','v_dict_src')]  []
t_default   MergeTree   []  [('m','dict_t')]      []
t_dict_src  MergeTree   []  []                    [('m','dict_q'),('m','dict_secret'),('m','dict_t')]
t_mv_target MergeTree   [('m','mv_chain')]        []  []
t_src       MergeTree   [('m','mv_inner'),('m','mv_join'),('m','mv_to')]  []  []
v_dict_src  View        []  []                    [('m','dict_v')]
```

These rows are all empty: every MV/RMV, `pv`, `v1`, `v2`, `v_dictget`, `v_dictfn`, `v_udf`, `v_noanalyzer`, `v_tf`, `k_kafka`, `t_dist`, `t_repl`, `t_url_nc`, `t_mysql`, `t_rmv_*`, `t_mv_chain_target` and the inner table.

The 25.3, 25.8 and 26.10 outputs have the same content. Only the order of array elements differs, and it also changes after a restart (25.8 was restarted and compared). **The array order is not stable, so sort it.**

Coverage:

| relationship | exposed? | where |
|---|---|---|
| MV source table → MV | yes | `dependencies_*` on the **source** table lists the MVs (reverse direction) |
| MV JOIN right-hand table → MV | **no** | `mv_join` appears only under `t_src`, not `t_dict_src` |
| MV → TO target | no on 24.8–25.8; yes on 26.10 through `target_table` | |
| MV chain (MV reading another MV's target) | yes, as source table → MV (`t_mv_target → mv_chain`) | |
| Dictionary → its source (TABLE source, view source, **QUERY source**) | yes | `loading_dependencies_*` on the dictionary, and the reverse on the source |
| Table `DEFAULT dictGet(...)` → dictionary | yes | `loading_dependencies_*` |
| View → view, view → table | **no** | |
| View with `dictGet` / `dictionary()` | **no** | |
| SQL UDF use | **no** (the UDF is also inlined into stored DDL, see Q5) | |
| RMV `DEPENDS ON` | **no** in `system.tables`. On 24.8 only, `system.view_refreshes.remaining_dependencies` showed `['m.rmv_a']` for `rmv_b` at that moment; the column is gone from 25.3 on | |
| Distributed → local table, URL → named collection | **no** | |

The server also enforces the dependencies it tracks on DROP, with `check_table_dependencies=1` as the default on every version:

```
DROP TABLE x.b2          -- b2 is a dictionary source  -> Code 630 HAVE_DEPENDENT_OBJECTS (all versions)
DROP DICTIONARY x.db4    -- used by a DEFAULT dictGet  -> Code 630 (all versions)
DROP TABLE x.b1          -- has a view on top          -> OK (not tracked)
DROP TABLE x.b3          -- is an MV source            -> OK
DROP TABLE x.tgt         -- is an MV TO target         -> OK
```

### Q2. `system.query_log` structured columns

The available columns:

- All versions: `databases`, `tables`, `columns`, `partitions`, `projections`, `views`, `used_aggregate_functions`, `used_aggregate_function_combinators`, `used_database_engines`, `used_data_type_families`, `used_dictionaries`, `used_formats`, `used_functions`, `used_storages`, `used_table_functions`, `used_row_policies`, `used_privileges`.
- From 25.8: also `used_executable_user_defined_functions` and `used_sql_user_defined_functions`.
- 26.10: also `used_number_of_joins`, `used_join_algorithms`, `used_join_kinds` and `used_join_strictness`.

#### (a) CREATE statements themselves

```sql
SYSTEM FLUSH LOGS;
SELECT <object>, tables, views, used_dictionaries, used_functions, used_table_functions
FROM system.query_log WHERE type='QueryFinish' AND query_kind='Create' AND ...
```

On all versions, `tables` holds **only the created object**. One exception is `CREATE TABLE m.t_dist AS m.t_src` → `['m.t_dist','m.t_src']`.

- `views` and `used_dictionaries` are always empty.
- `used_functions` lists function names, for example `v_dictget` → `['dictGet']` and `t_default` → `['_CAST','dictGet']`.
- `v_udf` logs `['multiply']`: the UDF is already expanded.
- `used_table_functions` works, for example `['dictionary']` and `['numbers']`.
- On 25.8 and 26.10, `used_sql_user_defined_functions` = `['m_udf_double']` for `CREATE VIEW m.v_udf`. **This is the only place the server records that a view uses a UDF.**

**CREATE logging does not give a view's or MV's sources.**

#### (b) Probes

Each probe ran once per version. Results are identical on all four versions unless noted.

| tag | query | `tables` | `used_dictionaries` | notes |
|---|---|---|---|---|
| sel_v2 | `SELECT * FROM m.v2 LIMIT 0` | `['m.t_src','m.v1','m.v2']` | [] | transitive closure, flat; direct and indirect not separated |
| sel_v_noanalyzer | `SELECT * FROM m.v_noanalyzer LIMIT 0` | `['m.t_src','m.v1','m.v_noanalyzer']` | [] | **works on all versions incl. 25.x** |
| sel_pv | `SELECT * FROM m.pv(p = 1) LIMIT 0` | `['m.pv','m.t_src']` | [] | parameter value needed |
| sel_v_dictget | `SELECT * FROM m.v_dictget LIMIT 0` | `['m.t_src','m.v_dictget']` | **[]** | `used_functions=['dictGet']`; no dictionary name |
| sel1_v_dictget | same, `LIMIT 1` with 1 row in `t_src` | same | `['m.dict_v']` | dictionary names appear only when it is actually called on rows |
| sel_v_dictfn | `SELECT * FROM m.v_dictfn LIMIT 0` | `['_table_function.dictionary','m.v_dictfn']` | `['m.dict_t']` | |
| sel_v_tf | `SELECT * FROM m.v_tf LIMIT 0` | `['_table_function.numbers','m.v_tf']` | | `used_table_functions=['numbers']` |
| sel_v_udf | `SELECT * FROM m.v_udf LIMIT 0` | `['m.t_src','m.v_udf']` | | `used_functions=['multiply']`, `used_sql_user_defined_functions=[]` (25.8+) |
| sel_mvjoin_q | the MV's SELECT run with `LIMIT 0` | `['m.t_dict_src','m.t_src']` | | both join sides |
| sel_mv_chain / sel_mv_inner | `SELECT * FROM m.mv_chain LIMIT 0` | `['m.mv_chain']` | | the MV's own select or target is not listed |
| sel_dist | `SELECT * FROM m.t_dist LIMIT 0` | `['m.t_dist','m.t_src']` | | the local table is listed |
| desc_v2 | `DESCRIBE TABLE m.v2` | [] | | |
| desc_sub_v2 | `DESCRIBE (SELECT * FROM m.v2)` | `['m.t_src','m.v1','m.v2']` | | no execution |
| exp_v2 / exp_plan_json_v2 / exp_estimate_v2 | `EXPLAIN [PLAN json=1 / ESTIMATE] SELECT * FROM m.v2` | `['m.t_src','m.v1','m.v2']` | | |
| exp_plan_v_noanalyzer | `EXPLAIN PLAN json = 1 SELECT * FROM m.v_noanalyzer` | `['m.t_src','m.v1','m.v_noanalyzer']` | | works on all versions |
| exp_qt / exp_syntax / exp_ast | `EXPLAIN QUERY TREE / SYNTAX / AST SELECT * FROM m.v2` | **[]** | | these do not log tables |
| INSERT INTO m.t_src | | `[inner, t_dict_src, t_mv_chain_target, t_mv_target, t_src]` | | `views=['m.mv_chain','m.mv_inner','m.mv_join','m.mv_to']` |

`async_insert` defaults to 1 on 26.10. There, the `Insert` row has `tables=['m.t_src']` and `views=[]`, and the pushed-to views are logged on a separate `query_kind='AsyncInsertFlush'` row.

Conclusion for Q2: `DESCRIBE (SELECT ...)`, `EXPLAIN PLAN` and `SELECT ... LIMIT 0` log a reliable **transitive table set**, including through analyzer-off views, on all versions. They do not log dictionaries used only through `dictGet` (that needs real rows), UDFs used from views, or the MV/RMV target.

### Q3. EXPLAIN variants as a source of referenced objects

These ran on the raw view text, the way ModHouse would pass it:

| query | 24.8 | 25.3 | 25.8 | 26.10 |
|---|---|---|---|---|
| `EXPLAIN QUERY TREE SELECT id FROM m.v1 SETTINGS allow_experimental_analyzer = 0` | **Code 48** | **Code 48** | **Code 48** | OK |
| same with `enable_analyzer = 0` | 48 | 48 | 48 | OK |
| `EXPLAIN PLAN json = 1 <same>` | OK | OK | OK | OK |
| `EXPLAIN SYNTAX <same>` / `EXPLAIN AST <same>` | OK | OK | OK | OK |
| `EXPLAIN QUERY TREE` / `EXPLAIN AST` of `... WHERE id = {p:UInt64}` | Code 456 | 456 | 456 | 456 |
| `EXPLAIN QUERY TREE SELECT * FROM m.nope` | 60 | 60 | 60 | 60 |
| `EXPLAIN SYNTAX SELECT * FROM m.nope` | 60 | 60 | OK | OK |
| `EXPLAIN AST SELECT * FROM m.nope` | OK | OK | OK | OK |

The 24.8–25.8 error for Code 48 is: `EXPLAIN QUERY TREE is only supported with a new analyzer. Set allow_experimental_analyzer = 1` (25.8: `SET enable_analyzer = 1`). **The failure affects 24.8 as well, not only 25.x.**

On 26.10, `system.settings` reports `enable_analyzer` and `allow_experimental_analyzer` with `is_obsolete=1`. The old analyzer is gone there, and the setting is silently ignored and rewritten to `true` (see Q5).

What each variant contains:

- **QUERY TREE** (analyzer): it lists the **direct** references, resolved and qualified, as `TABLE id: N, alias: __table1, table_name: m.v1` and `TABLE_FUNCTION ...`. `dictGet` appears as `FUNCTION ... function_name: dictGet` with a `CONSTANT` argument `'m.dict_v'`. **A SQL UDF is already expanded** (`function_name: multiply`), so the UDF name is lost. It fails on analyzer-off SELECTs on 24.8–25.8 and on parameterized SELECTs unless parameters are supplied.
- **PLAN json=1**: only the leaf storages show (`"Node Type": "ReadFromMergeTree", "Description": "m.t_src"`). Intermediate views are flattened away and dictionaries are not shown. Not useful for direct dependencies, but it is logged to `query_log.tables` (Q2).
- **SYNTAX**: on 24.8 and 25.3 it inlines both views and UDFs (`SELECT id * 2 AS d FROM (SELECT id FROM m.v1 WHERE id > 0) AS v2`). On 25.8 and 26.10 it only reformats (`SELECT m_udf_double(id) AS d FROM m.v2`); `run_query_tree_passes = 1` (25.8) gives `FROM m.v2 AS __table1` with the UDF inlined. The behaviour depends on the version, so it is not a dependency source.
- **AST**: parse only, identical on 24.8 and 26.10, and it works for missing objects and for analyzer-off SELECTs. It shows `TableIdentifier v1` unresolved (no default database, and CTE names such as `c` look the same as tables), `Function m_udf_double` (**the UDF name kept**) and `Function dictGet` with `Literal 'm.dict_v'`. There is no `json` option (`Code 115: Supported settings: optimize, graph`). Parameterized queries still fail with 456.

### Streaming queues and window / live views (2026-11-05)

Verified on 25.8.33 and 26.10.3.7 (single node with embedded Keeper; public bucket
`datasets-documentation`, `NOSIGN`).

**S3Queue waits for a materialized view.** `CREATE TABLE q (...) ENGINE = S3Queue('…/aapl_stock.cs*', NOSIGN, 'CSVWithNames') SETTINGS mode = 'unordered', keeper_path = …`, then 15 s
without an MV: `<keeper_path>/processed` is empty and `system.s3queue_log` has no rows for
`q`. After `CREATE MATERIALIZED VIEW mv TO dst AS SELECT * FROM q`, `dst` has all 8364
rows within 20 s and the file appears under `processed`. Same on both versions. So
S3Queue (and, by the shared `ObjectStorageQueue` code, AzureQueue — not tested) is
*lazy* like Kafka: the MV attached to it starts the flow. The URL must end with `/` or
contain a glob (code 457). On 26.10 the `s3()` table function refuses the server's own
credentials for public buckets unless `NOSIGN` is given (code 497).

**WINDOW VIEW and LIVE VIEW are gone in 26.10.** `CREATE WINDOW VIEW` and
`CREATE LIVE VIEW` are syntax errors (code 62); the parser's list of what may follow
`CREATE` on 26.10: `TOKEN, OR REPLACE, TEMPORARY, TABLE, DATABASE, SQL SECURITY,
DEFINER, MATERIALIZED, VIEW, DICTIONARY, USER, ROLE, QUOTA, ROW POLICY, MASKING POLICY,
SETTINGS PROFILE, FUNCTION, WORKLOAD, RESOURCE, NAMED COLLECTION, HANDLER, UNIQUE,
INDEX, HYPOTHETICAL` — object kinds keep appearing and disappearing between versions.
On 25.8 `CREATE WINDOW VIEW` needs `allow_experimental_window_view = 1` **and**
`allow_experimental_analyzer = 0` (code 1 otherwise); it creates an object with engine
`WindowView` that is not listed in the source table's `dependencies_table`; with a
processing-time `tumble(now(), INTERVAL 1 SECOND)` window into a `TO` table nothing was
emitted within 12 s, neither for rows inserted before creation nor for 7 rows inserted
after (behaviour not established further — the feature is removed).

### References the server does not see, replicas (2026-11-06)

Verified on 24.8.14, 25.3.14, 25.8.33, 26.10.3.7 (single node) and on the cluster of two
(`docker/cluster`, 25.3). Prompted by an external review of H3–H4.

**Dictionary names.** `dictGet(concat('p.d_', k), …)` with a column is refused (code 43,
"expected a const string"), `dictHas` likewise (code 44) — on every version. A
*constant expression* is accepted: `CREATE VIEW … dictGet(concat('p.d_', 'a'), …)` and
`dictGet(currentDatabase() || '.d_a', …)` (inside the database) succeed and are stored
as written. For a view the edge is in neither `system.tables` nor a probe. For a column
`DEFAULT dictGet(concat('p.d_', 'a'), …)` the server does record
`loading_dependencies = [('p','d_a')]`.

**Probe `DESCRIBE (SELECT * FROM x)` → `query_log`** (identical on all four versions):

| x | `tables` | `used_table_functions` |
|---|---|---|
| table `Merge('p', '^t_ev_')` | `['p.t_merge']` — underlying tables **not** listed | |
| view over `merge('p', '^t_ev_')` | `['_table_function.merge', 'p.v_merge_fn']` | `['merge']` |
| view over the `Merge` table | `['p.t_merge', 'p.v_merge_tbl']` | |
| view with `joinGet('p.t_j', …)` | `['p.t_a', 'p.v_joinget']` — the Join table **not** listed | |
| view over `remote('localhost', 'p', 't_a')` | `['_table_function.remote', 'p.t_a', 'p.v_remote']` | `['remote']` |
| view with `if(…, dictGet('p.d_a', …), dictGet('p.d_b', …))` | `['p.t_a', 'p.v_dict_if']` — no dictionaries | |
| table `Buffer('p', 't_a', …)` | `['p.t_buf']` — destination **not** listed | |

`system.tables` dependency columns are empty for all of these; only the dictionaries'
own sources show. A `merge()` regex built from a constant expression
(`concat('^t_', 'ev_')`) is accepted.

**Replicas.** After `ON CLUSTER` DDL (ReplicatedMergeTree tables, a dictionary, a
`DEFAULT dictGet`, an MV), `dependencies_*` and `loading_dependencies_*` are identical on
ch1 and ch2, and on ch2 after its restart (metadata reloaded from disk). This closes the
corresponding item of "Not verified" for an `Atomic` database; the `Replicated` database
engine stays unverified (refused by preflight anyway).

### Other server sources (2026-11-06)

Same versions, single node (`log_query_views` and `query_views_log` on by default).

**`system.query_views_log` after an `INSERT` probe** gives the real trigger edges with
the target of each MV, on every version (`target_table` of `system.tables` exists only
on 26.10). Insert into `t_src` with `mv1 TO t_mid` (JOIN `t_j`) and `mv2 TO t_end` over
`t_mid`:

```
p.mv1  Materialized  p.t_mid  ins:src
p.mv2  Materialized  p.t_end  ins:src
```

The `Insert` row of `query_log` has `views = ['p.mv1','p.mv2']` and
`tables = [t_end, t_j, t_mid, t_src]`. An insert into `Buffer('p', 't_src', …)` logs only
`tables = ['p.t_buf']`, but the flush to `t_src` fires `mv1` / `mv2` and their
`query_views_log` rows carry the `initial_query_id` of the insert into the buffer: the
forwarding is visible through the views it fires.

**Names of a refresh in `system.tables`** (seen on 26.3, 2026-12-14): while the refresh of a
view with `TO` runs, its result is a table `.tmp.inner_id.<uuid>`; when it is done, the two
tables are swapped, and one is listed as `_tmp_replace_<hash>_<random>` for a moment. It is no
object of anyone: a read of the catalog waits for it to go, and lists one that stays.

**`system.view_refreshes`** lists RMVs on every version (status `Scheduled` right after
creation). A non-`EMPTY` RMV refreshes at creation on every version (`EVERY` and
`AFTER`: 3 of 3 rows in the target after 3 s; `EMPTY`: 0, `last_success_time` NULL).
Columns differ: 24.8 has `remaining_dependencies`, `last_refresh_result`,
`refresh_count`; 25.3+ has `uuid`, `last_refresh_replica`, `retry`. `SYSTEM WAIT VIEW`
exists from 25.x (syntax error on 24.8). On 24.8 `EVERY 1 DAY` created at 20:31 has
`next_refresh_time` two midnights ahead, 25.8+ the next midnight.

**Two RMVs into one `TO` table** are refused on 25.3+ (code 36, "already a target of
another refreshable materialized view"), accepted on 24.8.

**`system.dictionaries`** of an unloaded dictionary: `status = NOT_LOADED`, `origin` =
its UUID, `source` and `type` empty — they are filled on load. A dictionary is not
loaded at `CREATE` (its source is not validated then, Q4); `status` / `last_exception`
after a forced load are where a broken source shows.

**`system.functions`**: SQL UDFs with `origin = 'SQLUserDefined'` and their
`create_query`, on every version. UDFs are server-wide, not per database.

**`system.table_engines`**: capability flags only (`supports_ttl`, `supports_replication`,
…; 26.10 adds `description`, `syntax`, …). Nothing tells whether an engine writes by
itself: the passive list stays a config default.

Present on every version: `named_collections`, `kafka_consumers`, `mutations`,
`server_settings`, `query_views_log`.

### Facts behind the H3 graph (2026-11-06)

Verified on 25.5.11.15 (single node and the cluster of two) while building the object
graph of `schema refresh`; the integration tests of H3 run them on the whole matrix.

- **`EMPTY` is not stored.** `CREATE MATERIALIZED VIEW … REFRESH … EMPTY AS …` prints
  without `EMPTY` in `create_table_query` / `SHOW CREATE`; `system.view_refreshes` shows
  `last_refresh_time` NULL until the first refresh. Only the source file tells.
- **`IN` with a table is printed in parentheses:** `x IN t`, `x GLOBAL IN t`,
  `x NOT IN t` are stored as `(x IN (t))` etc.
- **An MV fires also when it writes nothing:** with `WHERE s = 'never'` it is in
  `query_views_log` (`written_rows = 0`), and so is the MV downstream of its target.
- **A probe row needs one column:** `INSERT INTO t (c) SELECT defaultValueOfTypeName('T')`
  fills the other columns with their defaults.
- **`OPTIMIZE TABLE <buffer>` flushes a `Buffer`**; the MVs that fire carry the
  `initial_query_id` of the `OPTIMIZE`, not of the insert into the buffer.
- **`SYSTEM WAIT VIEW`** of an RMV whose refresh failed fails with code 730
  (`REFRESH_FAILED`) and the cause in the message; `view_refreshes.exception` keeps the
  cause with a stack trace. `SYSTEM REFRESH VIEW` + `WAIT VIEW` runs the first refresh of
  an `EMPTY` view.
- **`last_refresh_time` is the start of a running attempt** (column comment: "finished
  (if known) or started (if unknown or still running)"); on 25.5 right after `CREATE`
  the view is `Running` with `last_refresh_time` set and `exception` empty, and
  `SYSTEM WAIT VIEW` called just before the attempt starts returns at once. A failed
  attempt is retried (`retry` 1, 2, then `Scheduled` with the `exception`): a retry
  after rows arrive succeeds and clears `exception`. Checked 2026-11-13 on 25.5.11.15
  (the flaky `TestGraphProbesFailures`: the data-flow probe's row made the retry pass).
- **`MaterializedPostgreSQL`** connects at `CREATE` (code 1001 without a reachable
  server; `allow_experimental_materialized_postgresql_table = 1` needed): an MV over it
  can be tested only with a PostgreSQL server.
- **The password of `remote()` is hidden** in `SHOW CREATE` (`'[HIDDEN]'`), so a view
  over `remote()` with a password is dumped with the placeholder written by hand.
- **An RMV calling a parameterised view by its bare name fails every refresh on 25.5**
  (`Unknown table function pv`, code 46): at `CREATE` the server qualifies table names
  with the session database but leaves the table-function call unqualified, and the
  refresh resolves it against `default`. On 26.8 the same RMV refreshes.
  Pinned by `TestGraphBareParameterisedViewInRMV`: fails on 25.5 and 25.8, refreshes on
  26.3 and later.
- **25.8 prints a qualified parameterised-view call as one quoted name:**
  `FROM p.pv(n = 10)` is stored as ``FROM `p.pv`(n = 10)`` (25.5 and 26.x print
  `p.pv(n = 10)`).
- **The `QUERY` of a `CLICKHOUSE` dictionary source runs in the default database of
  the source user**, not in its `DB`: `FROM customers` loads only where that default is
  the database of the dictionary.

### The probes of H10 (2026-11-09)

The defects of section 7, read in the source, probed on the releases
of the matrix (`clickhouse local` of each image, the single and cluster environments of
`make up`, `make test-cross` 25.5 ↔ 26.10):

- **`//` comments** (A3): `SELECT 1 // don't; ok` and `formatQuery` read `//` as a
  comment to the end of the line on 25.3, 25.5, 25.8, 26.3, 26.8, 26.10. goose ends a
  statement at a line whose last word (before a word starting with `--`) ends with `;`:
  a `;` at the end of a line inside a `//`, `#` or `/* */` comment or a multi-line
  literal cuts the statement, and two statements on a line go as one.
- **Quoting**: `formatQuery` prints an identifier with a backquote and a backslash as
  `` `a\`b\\c` `` and a literal as `'a\nb\''` (25.5, 26.10): backslash escapes, not
  doubled quotes.
- **The lock** (A1): eight contenders for a stale KeeperMap row (26.8, cluster), the
  stale-row delete without `keeper_map_strict_mode`: two runs held the lock at once in
  two of five runs of three rounds; with strict mode on the delete, the heartbeat and the
  release, never on 26.8 — but once on 25.5 (server config `odd`): the stale row deleted
  and created again starts at the same Keeper version, so a contender's strict delete of
  the stale row removed the new one. Taking the stale row over with a strict `UPDATE`
  (the version only grows) gave no double holder in ten runs on 25.5. Under contention a
  strict insert fails with code 999 "Transaction failed (Node exists)" while the read
  that follows may find no row (released between).
- **Replicas** (A2): with `alter_sync = 2` a column added `ON CLUSTER` to a
  `ReplicatedMergeTree` is on both replicas when the statement returns (26.8); the
  secondary queries carry the settings of the initial one. `mutations_sync = 2` as a
  default was tried and dropped: under the load of ci-local the distributed DDL queues of
  every cluster stalled for minutes (the DDL worker of a host runs one task at a time,
  and a synchronous mutation holds it until every replica has finished).
- **Hidden secrets** (A4): 26.10 prints the password of a URL engine as
  `'https://user:[HIDDEN]@example.com/x.csv'`, 25.5 prints it; a Kafka SASL password
  and the keys of `S3(…)` are hidden by both.
- **Nullable** (A5): on 26.8 with `data_type_default_nullable = 1` on the connection,
  `CREATE TABLE t (id UInt64, v UInt8)` gives `Nullable` columns and `ALTER ADD COLUMN
  v UInt8` a plain `UInt8` (the changelog: fixed in 26.10).
- **An MV created again** (A6): create, `DROP TABLE mv` without `SYNC`, create again,
  insert, wait past `database_atomic_delay_before_drop_table_sec = 2`, insert again: the
  edge `src → mv` stays and both rows arrive on 25.5.11, 25.8.33 and 26.8.36 — on an
  idle server. Under the load of ci-local the corpus reproduced it on 25.5.11: Highlight
  drops `trace_span_name_mv` and `phonehome_mv` without `SYNC` and creates them again
  (migrations 000086, 000143), and both fired on no table after the replay. With
  `database_atomic_wait_for_drop_and_detach_synchronously = 1` on every statement (each
  `DROP` synchronous) the corpus passes.
- **Implicit indexes** (found by the `odd` config): with `add_minmax_index_for_numeric_columns
  = 1`, 25.5 and 25.8 print `INDEX auto_minmax_index_<column> <column> TYPE minmax()
  GRANULARITY 1` for every numeric column after any `ALTER` of the table (not before it;
  never on 26.3, 26.8, 26.10), and a `CREATE` with such an index fails with code 36
  "uses a reserved index name". On 25.5 the implicit indexes also fail mutations of
  ordinary migrations (code 47 "Cannot apply mutation because it breaks skip index
  auto_minmax_index_orders" for examples/shop), so the setting is tested per table, not
  in the server config. `default_compression_codec` of the MergeTree settings of the
  server does not reach `SHOW CREATE`.
- **Proof of order**: with `check_referential_table_dependencies = 1` a `DROP` of a
  table read by a view, of the target of an MV and of the source table of a dictionary
  fails with code 630 (HAVE_DEPENDENT_OBJECTS) (26.8); dropped in the reverse order of
  creation, they go.

### What the source says about the catalog (2026-11-08)

- **The server keeps a full referential graph and enforces it on `DROP` / `RENAME` /
  `DETACH PERMANENTLY` with `check_referential_table_dependencies = 1`** (default 0;
  code 630 `HAVE_DEPENDENT_OBJECTS`; `InterpreterDropQuery.cpp:389-392`,
  `InterpreterRenameQuery.cpp:178-180`, `DatabaseCatalog.cpp:2108-2139`; tests `02552_…`,
  `03802_…`, `04260_…`, `04409_…`; exists on 25.5). Edges, by name, from the AST, with or
  without the analyzer (`DDLDependencyVisitor.cpp:106-345`): table expressions of a view /
  MV / RMV `SELECT` with subqueries, the MV `TO` target, `CREATE … AS t`, `dictGet*` /
  `dictHas` / `joinGet` anywhere, `IN t`, `dictionary()`, `remote()` / `cluster()` and
  `Distributed` with a local shard only, `Buffer`, the `Dictionary` engine, `Alias`,
  `TimeSeries`, local dictionary `TABLE` and `QUERY` sources. **Not tracked:** `Merge` /
  `merge()`, RMV `DEPENDS ON`, SQL UDFs, bodies with a `{db:Identifier}` parameter
  (26.8+). Use (H10): a proof of the order of `schema.lock` — drop the scratch database
  of refresh in reverse lock order with the setting; a code 630 is an edge the lock
  lacks (match the code, not the message). New.
- **Nothing hidden beyond `system.tables` (`dependencies_*`, `loading_dependencies_*`,
  `target_*`), `system.dictionaries`, `system.view_refreshes`, `system.query_views_log`:**
  the server's own `/schema` page (26.6) builds its graph from exactly these
  (`programs/server/schema.html:991-1032`). Confirms "no single server source".
- **`dependencies_table` may come to list plain views** (open PR #92472, 2026-11-11:
  `getAllDependentViews` instead of `getDependentViews`): today it lists exactly the MVs
  an insert fires. ModHouse takes `fires_on` only from dependents with engine
  `MaterializedView` (`ddl.firesOn`), so a plain view never gets an edge. Review comment
  and follow-up: [upstream/01](../upstream/01-dependencies-table-semantics.md). New.
- **On head (≈ 26.11) dependency arrays are filtered by grants** (no `SHOW TABLES` → the
  name is dropped; `StorageSystemTables.cpp:463-467`, test `05055_…`). A restricted
  deploy user silently loses edges: preflight checks the grant, or a missing external
  edge is unknown, not absent. New.
- **Teardown by the server:** `DROP DATABASE` drops in reverse topological order —
  loading dependencies from 26.2, referential ones from 26.8 (`CHANGELOG.md:5834`,
  `:2498`). On 25.5 ModHouse keeps its own reverse order. A table read by a scalar subquery
  in a `CONSTRAINT` is a loading dependency from 26.10. New.
- **Lazy load per dictionary** (`dictionary_lazy_load` setting of a dictionary, 26.7) and
  `system.dictionaries.is_lazy` (26.10): the eager refusal looks at the dictionary first
  (moot: H11 removed sentinels, refresh loads dictionaries with their real values).
  Refines.
- **`allow_materialized_view_with_bad_select` relaxes only the `TO` target lookup and the
  column check** (`InterpreterCreateQuery.cpp:1430-1515`); never for RMVs; the source
  table is still required (its docs say otherwise; the probes observed code 60 (Q4) — trust
  the probes). The server cannot be asked to accept a wrong order. Confirms.
- **`system.tables.metadata_version`** counts ALTERs of a ReplicatedMergeTree (0 for other
  engines; test `02989_system_tables_metadata_version`): `verify` compares it across
  replicas (`clusterAllReplicas`) to find a replica that has not converged (A2). New.
- **`system.dropped_tables`** lists objects dropped without `SYNC` for
  `database_atomic_delay_before_drop_table_sec` (480 s); `UNDROP` brings them back. A
  check before re-creating a name (A6), an undo window. New.

## 3. The text of DDL: validation, formatting, macros

### Q4. CREATE-time validation (scratch database `x` with only `x.src` and `x.tgt`)

The coordinator ran a separate check in a database `ord` with matching results: view on missing table → 60, dictGet on missing dict → 36 (view and DEFAULT), MV FROM missing → 60, MV TO missing target → OK on 24.8/25.3 and 60 on latest, dictionary on missing CH source table → OK, Distributed on missing local table → OK. My full matrix:

| object referencing a missing thing | 24.8 | 25.3 | 25.8 | 26.10 |
|---|---|---|---|---|
| VIEW `FROM x.missing` | 60 | 60 | 60 | 60 |
| VIEW `FROM x.missing SETTINGS allow_experimental_analyzer=0` | 60 | 60 | 60 | 60 |
| parameterized VIEW `FROM x.missing WHERE id={p:UInt64}` | **OK** | OK | OK | OK |
| VIEW selecting a missing column | 47 | 47 | 47 | 47 |
| VIEW `dictGet('x.nodict',..)` in SELECT list | 36 | 36 | 36 | 36 |
| VIEW `dictHas('x.nodict',..)` only in WHERE | **OK** | OK | OK | OK |
| VIEW `FROM dictionary('x.nodict')` | 36 | 36 | 36 | 36 |
| VIEW using a missing SQL UDF | 46 | 46 | 46 | 46 |
| MV `TO x.missing_tgt` | **OK** | **OK** | 60 | 60 |
| MV `FROM x.missing` (TO / inner engine) | 60 | 60 | 60 | 60 |
| MV `JOIN x.missing` | 60 | 60 | 60 | 60 |
| MV `dictHas('x.nodict')` only in WHERE | OK | OK | OK | OK |
| MV `dictGet('x.nodict')` in SELECT list | 36 | 36 | 36 | 36 |
| MV whose SELECT has a column not in the TO target | OK | OK | 8 | 8 |
| DICTIONARY `SOURCE(CLICKHOUSE(TABLE 'missing'))` | OK | OK | OK | OK |
| DICTIONARY `SOURCE(CLICKHOUSE(QUERY '... FROM x.missing'))` | OK | OK | OK | OK |
| TABLE `DEFAULT dictGet('x.nodict',..)` | 36 | 36 | 36 | 36 |
| TABLE `DEFAULT missing_udf(id)` | 46 | 46 | 46 | 46 |
| RMV `DEPENDS ON x.missing_rmv` | **OK** | OK | OK | OK |
| RMV `FROM x.missing` | 60 | 60 | 60 | 60 |
| RMV `TO x.missing_tgt` | OK | OK | 60 | 60 |
| Distributed over missing local table | OK | OK | OK | OK |
| Distributed on unknown cluster | 701 | 701 | 701 | 701 |
| `CREATE TABLE x.a AS x.missing` | 390 | 390 | 390 | 390 |
| `URL(nc_missing)` | 669 | 669 | 669 | 669 |
| `Merge('x','^missing')` | OK | OK | OK | OK |
| `CREATE FUNCTION f AS (a) -> missing_udf(a)` | OK | OK | OK | OK |
| `CREATE FUNCTION f AS (a) -> (SELECT count() FROM x.missing)` | OK | OK | OK | OK |

The MV/RMV TO-target and column-mismatch checks are controlled by `allow_materialized_view_with_bad_select`:

- 24.8: the setting does not exist (code 115).
- 25.3: defaults to 1.
- 25.8 and 26.10: default to 0.

With the setting at 1 (as a client setting, or even inside the MV's own `SELECT ... SETTINGS allow_materialized_view_with_bad_select = 1`), MV `TO missing` succeeds on 25.8 and 26.10. MV `FROM missing` still fails with 60.

Implication: retrying on unknown objects in a scratch database finds the order for view/MV sources, dictGet/dictionary() in SELECT lists and DEFAULTs, UDFs, named collections and `CREATE ... AS`. It cannot find these:

- dictionary sources;
- RMV DEPENDS ON;
- MV TO targets on 24.8/25.3 (or with the bad-select setting on);
- Distributed and Merge underlying tables;
- parameterized views;
- dictGet/dictHas used only outside the SELECT list;
- UDF bodies.

Error codes to treat as "missing object": 60, 36 (BAD_ARGUMENTS, so check the message: `Dictionary (...) not found`), 46, 390, 669. Code 47 also fires for a missing column of an existing object.

### Q5. SHOW CREATE across versions and settings

`SHOW CREATE TABLE|DICTIONARY m.<obj> FORMAT TSVRaw` for every object, diffed against 24.8.

**Version differences (default settings)**:

1. RMVs (`rmv_a`, `rmv_b`) on 25.3, 25.8 and 26.10 gain a line `DEFINER = default SQL SECURITY DEFINER` that 24.8 does not print. Plain views and MVs show no DEFINER on any version.
2. On 26.10, `v_noanalyzer` (created there with `= 0`) is shown as `SETTINGS allow_experimental_analyzer = true`. **26.10 rewrites the setting to true.** It also echoes the rewritten text in error messages.
3. On 25.x and 26.10 (`print_pretty_type_names=1` by default on all versions), named Tuple/Map types print across several lines:
   ```
       `tp` Tuple(
           a UInt8,
           b Array(Tuple(
               c String,
               d Nullable(Int32)))),
   ```
   24.8 prints `Tuple(a UInt8, b Array(Tuple(c String, d Nullable(Int32))))` on one line even though the setting is 1.
4. Everything else was byte-identical across all four versions.

Points that hold on every version:

- `LIFETIME(0)` becomes `LIFETIME(MIN 0 MAX 0)`.
- Explicit columns are added to views and MVs.
- `SETTINGS index_granularity = 8192` is added.
- Columns are backquoted.
- `CREATE TABLE AS` is expanded.
- `Nested` is flattened to `n.a Array(..)` unless the table was created with `flatten_nested=0`, which stores and shows `` `j` Nested(p UInt8, q String) ``.
- Secrets show as `'[HIDDEN]'` (MySQL password, dictionary `PASSWORD`).
- **SQL UDFs are inlined into the stored view definition**: `CREATE VIEW m.v_udf ... AS SELECT id * 2 AS d FROM m.t_src`. The UDF name is gone from SHOW CREATE and `as_select`.

**Settings** (diff against the default output of the same version):

| setting | effect |
|---|---|
| `show_table_uuid_in_table_create_query_if_not_nil=1` | every object (33/33) gets `UUID '...'`; inner-engine MVs also get `TO INNER UUID '...'` (all versions) |
| `format_display_secrets_in_show_and_select=1` | no effect while the server setting `display_secrets_in_show_and_select=0` (the default). With the server setting at 1 (restart), the real `'mysqlsecret'` and `PASSWORD 'secretpw'` show on all versions; without the query setting they stay `[HIDDEN]` |
| `print_pretty_type_names=0` | 25.x and 26.10: back to single-line types; 24.8: no change |
| `compatibility='23.8'` | same as `print_pretty_type_names=0` (on 25.x and 26.10 it changes only `t_types`); 24.8: no change |
| `flatten_nested` | affects CREATE (storage), not SHOW |

`system.named_collections.collection`: 24.8 to 25.8 show values (the user has `show_named_collections_secrets`). 26.10 shows `[HIDDEN]` for every value unless `format_display_secrets_in_show_and_select=1` and the server setting are both on.

**formatQuery()**. Every SHOW CREATE output from every version was fed through `SELECT formatQuery('<ddl>')` on every version (16 combinations × 33 objects):

- No errors. 24.8 parses the 25.x/26.x `DEFINER` lines and multi-line types, and the reverse also works.
- **Idempotent everywhere**: `formatQuery(formatQuery(x)) = formatQuery(x)`.
- On the same server, `formatQuery(SHOW CREATE x) = SHOW CREATE x` (a fixed point). The only exception is pretty types: the 24.8 formatter turns 25.x+ multi-line types into one line, and 25.x+ formatters do the reverse.
- With the same input, all four servers produce identical output except for named Tuple/Map types (24.8 vs others). With `print_pretty_type_names=0`, 26.10 formatQuery also prints them on one line, so pinning that setting makes the formatter agree across versions.
- The remaining cross-version differences are real content: the RMV `DEFINER` line, and the analyzer setting rewritten to `true`.
- `formatQuery` does **not** hide secrets (the MySQL password stays as given) and keeps the `'[HIDDEN]'` literal when that is the input.

### Q6. Macros

- `SELECT * FROM system.macros` → `cluster probe_cluster`, `replica r1`, `shard 01` on all versions. `getMacro('cluster')` → `probe_cluster`.
- SHOW CREATE, `create_table_query` and `engine_full` show macros **unexpanded** on all versions: `Distributed('{cluster}', 'm', 't_src', rand())` and `ReplicatedMergeTree('/clickhouse/tables/{shard}/m/t_repl', '{replica}')`.
- Expanded values appear in `system.replicas.zookeeper_path` (`/clickhouse/tables/01/m/t_repl`) and `replica_name` (`r1`).
- `ENGINE = ReplicatedMergeTree` with no arguments:
  - Without `ON CLUSTER` it fails with code 36 on all versions ("Macro 'uuid' ... only for ON CLUSTER ... / when the UUID is explicitly specified").
  - With `ON CLUSTER '{cluster}'` it succeeds. SHOW CREATE then prints the filled-in default `ReplicatedMergeTree('/clickhouse/tables/{uuid}/{shard}', '{replica}')`, still with macros unexpanded, and `zookeeper_path` = `/clickhouse/tables/<uuid>/01`.
  - SHOW CREATE does not keep `ON CLUSTER`.

### One object printed by two releases (H6, 2026-11-07)

25.5.11 and 26.10.3, single servers; `formatQuery` and `SHOW CREATE` / `engine_full`:

- A parameterised-view call `x.pv(p = 1)` is printed by 25.5 as `x.pv(p = 1)`, by 26.10
  as one quoted name `` `x.pv`(p = 1) ``; both releases accept both spellings and mean
  the same call (`` `x.t` `` without a call is one name on both: unknown table).
- 26.x keeps the parentheses a statement was written with (several levels collapsed to
  one): `if(a, 1, (if(b, 2, 3)))`, `f((a))`, `arrayMap((x -> x), arr)`, `-(a)`, `NOT
  (a)`, `[(a)]`, `((a, b))`, `PARTITION BY (a)`; 25.5 drops every redundant one. On one
  server `EXPLAIN AST` of both spellings is equal (and differs for `(a + 1) * 2` vs
  `a + 1 * 2`); `EXPLAIN AST` shows `SETTINGS` as `Set`, without values.
- `a IN ((1, 2))` is printed `a IN tuple((1, 2))` by 25.5 and `a IN (1, 2)` by 26.10.
- `Distributed`, `Buffer` and `Merge` store their database argument as a string literal
  (`Distributed(default, x, t)` → `Distributed('default', 'x', 't')`, both releases).
- 26.10 stores `SETTINGS allow_experimental_analyzer = 0` of a view as `= true` (formatQuery
  keeps 0; the CREATE changes it): the object differs from the same statement on 25.5,
  and a lock written on 26.10 does not adopt a database of 25.5 (a real difference by the
  user's decision).

### What schema refresh of M0a keeps (2026-11-24)

Asked of 25.5 and 26.10 (clickhouse-local, `formatQuery`):

- **`DROP TABLE` takes several names**: `DROP TABLE IF EXISTS a, db.b ON CLUSTER c SYNC`
  (also `DROP DICTIONARY a, b`), and `DROP TABLE` drops a view among them. `REPLACE TABLE
  t (…) ENGINE …` creates the table again with the new definition. `sqlfile.History`
  follows both (`TestHistory`, `TestRefreshDropRenameReplace`).
- **`EMPTY` of a refreshable view is not kept**: neither `create_table_query` nor `SHOW
  CREATE` shows it, before or after `ALTER TABLE … MODIFY QUERY`. The server takes it
  after the columns and the engine, before `DEFINER` / `SQL SECURITY` and `AS`.
- **A setting of a query in the `SETTINGS` of a `CREATE TABLE` is applied and not
  shown**: `CREATE TABLE lc (x LowCardinality(UInt8)) … SETTINGS
  allow_suspicious_low_cardinality_types = 1` succeeds and `SHOW CREATE` shows only the
  settings of the table (`index_granularity`); the same `CREATE` from that DDL fails with
  code 455. A dump from the server keeps both from the definition
  (`TestRefreshKeepsWhatTheServerDoesNot`).
- **A Kafka table takes no `ALTER`**: `MODIFY SETTING` and `ADD COLUMN` are
  `NOT_IMPLEMENTED` (code 48); a dictionary has no `ALTER` either. The placeholders put
  back after an `ALTER` (M0a) concern MergeTree tables and views; a Kafka table or a
  dictionary is defined again by a full `CREATE`.

### A view over a dropped table (2026-12-04)

Asked of 26.3: `create_table_query` of a view qualifies every table of its query with
the database, a CTE never (`WITH x AS (SELECT id FROM t) SELECT id FROM x` shows `FROM
modhouse.t` and `FROM x`), and keeps the qualified name after the table is dropped. A
parameterised view over a table that does not exist is created, qualified (`CREATE VIEW
pv AS SELECT id FROM gone WHERE id = {n:UInt64}` shows `FROM modhouse.gone`); a plain
view over it is refused (code 60). So a qualified name of the database that is no object
is a table that is gone: the object graph reports it as missing (`TestGraphScan`; a
history that drops a table and then creates a parameterised view over it,
`TestCorpus/laminar`, cuts 28 and 29).

### What the source says about the text of DDL (2026-11-08)

- **Format → parse → format is guaranteed for the one-line form only.** Debug and
  sanitizer builds assert, for every executed query (so every stateless test), that
  parse(format(ast)) has the same tree hash and that formatting again gives the same
  string — one-line, secrets shown, no pretty types, `when_necessary`, backticks
  (`src/Interpreters/executeQuery.cpp:2751-2885`). The multi-line `formatQuery` form is
  not asserted. Releases keep fixing formatter bugs that changed meaning (`` `any`((SELECT…)) ``,
  `SOME`, `UNION` with a parenthesised `EXCEPT`, `tupleElement` with an alias: 26.7–26.10),
  so a view stored by an older release can hold text a newer one reads differently. Use:
  `formatQuerySingleLine` (23.10) for the canonical DDL of the lock; multi-line for files
  a person reads (H11). Refines "idempotent". Done (H11): canonical DDL on one line,
  diffs multi-line.
- **The settings that change the printed DDL are exactly those ModHouse pins**
  (`ddl.readSettings`): `print_pretty_type_names`,
  `show_table_uuid_in_table_create_query_if_not_nil`,
  `show_create_query_identifier_quoting_rule` / `_style` (24.10),
  `format_display_secrets_in_show_and_select` (secrets also need the server setting and
  the `displaySecretsInShowAndSelect` grant; `src/Databases/RenderedCreateQuery.cpp:38-48`).
  `formatQuery` honours only `print_pretty_type_names`, `implicit_select` and the parser
  limits: it ignores the quoting settings, always shows secrets, and throws past
  `max_query_size` (256 KiB by default). `create_table_query` is one-line, `SHOW CREATE`
  multi-line. Refines Q5.
- **Which names stay quoted under `when_necessary` is a per-release keyword list:**
  `inf`, `infinity`, `nan`, `true`, `false`, `distinct`, `all`, `some`, `table`,
  `select`, `from`, `values`, `not`, `as`, `interval`, … (`src/IO/WriteHelpers.cpp:95-150`);
  column, codec and dictionary attribute names are always quoted. The `bareName` regex
  (`canonical.go:316`) would unquote `values` or `from`. Use (H11): write backquoted
  names after token edits and let `formatQuery` decide again. New. Done (H11).
- **Printing changes between releases not in the probes:** a view / MV with `COMMENT`
  prints it before `AS SELECT` (26.2, #96293); redundant parentheses are remembered from
  26.5 (#92340; the "26.x keeps parentheses" fact is 26.5+); a single CTE is printed with
  newlines (26.7); an `Alias` table without its column list (26.10); implicit min-max
  indices of `add_minmax_index_for_numeric_columns` / `_string_columns` no longer shown
  or stored (25.12, #91429); default compression size-aware LZ4 / ZSTD(3) (26.9). Use:
  cross-version cases of H10 / H13, the `odd` profile. New.
- **No statement splitter on the server; `formatQueryOrNull` (23.11) checks one.** A
  trailing `;` is accepted, a second statement fails ("Multi-statements are not
  allowed"), a cut statement is a syntax error (`src/Parsers/parseQuery.cpp:640-670`): a
  non-NULL result per piece proves exactly one statement (when the piece has no `${VAR}`
  outside a literal). `clickhouse-format -n` splits with the real parser but drops
  comments, hides secrets by default (`--show_secrets` off) and prints pretty types: a CI
  oracle over the corpus, not a runtime tool. New. Covered (H11): the corpus runs every
  statement the lexer splits as one query (a second statement or a cut one fails there),
  which is the check of `formatQueryOrNull`.
- **Name and kind of an object from the server: 26.8+ only.** `parseQueryToJSON` /
  `formatQueryFromJSON` (`src/Functions/parseQueryToJSON.cpp:144`; keys `type`,
  `database`, `table`, `cluster`, `as_table` pinned by `04054_ast_json_serialization`);
  the JSON shape still changes per release. Below the supported range: a CI cross-check of
  the lexer on 26.8+, not a replacement. `EXPLAIN AST` does not give the kind. New.
- **No SQL surface strips a database qualifier on 25.5; `RESTORE DATABASE a AS b`
  rewrites references** in table expressions, MV targets, RMV `DEPENDS ON`, the first
  argument of `dictGet` / `joinGet`, `IN`, `Merge` / `merge()`, the `Dictionary` engine
  and a local `CLICKHOUSE` dictionary source — not `Distributed` arguments or a
  dictionary `QUERY` (`src/Databases/DDLRenamingVisitor.cpp`; tests
  `05024_restore_rename_rewrites_refresh_depends_on`, `05027_restore_rename_keeps_table_alias`).
  Use (H11): an oracle for the token rules of the dump transform on the corpus (needs a
  backup disk on the test server). New. Not taken in H11: after H11 the dump transform
  serves only `dump` of a live database and objects without a one-statement definition
  (proven by the install of the written files in refresh); the oracle waits for a backup
  disk in the test bed (H14).
- **The stored definition drops `IF NOT EXISTS`, `OR REPLACE`, `POPULATE`, `EMPTY`,
  `AS other` and the `AS SELECT` of non-views** (`src/Databases/DatabasesCommon.cpp:371-388`);
  `SHOW CREATE` prints the stored AST with the reading server's formatter. The release
  that created an object shows only as AST content, never as layout — supports
  re-formatting with the live server. Refines.
- **Query parameters `{x:Identifier}` cannot replace `${VAR}`:** substituted in the
  `CREATE` header and the MV `TO` target, but a view body keeps them and becomes a
  parameterised view (`04654_create_view_param_db_in_body`,
  `03573_create_query_parameters_in_to_in_materialized_view`). New.

## 4. Applying DDL and data flows

### An MV that loses its source edge on an upgrade path (2026-11-07)

On 25.5 (cluster of two), an existing schema installed, then two of its migrations: the
first (`DROP TABLE IF EXISTS mv_orders_history ON CLUSTER` — without `SYNC` —, an
`ALTER` of its target, `CREATE MATERIALIZED VIEW IF NOT EXISTS` of the same MV), the
second (`DROP DICTIONARY` × 2, `DROP TABLE` of another MV without `SYNC`, `DROP TABLE
orders_with_customers … SYNC` — that MV's target): after the last statement
`raw_orders.dependencies_table` is empty on both replicas
and an insert into it fires nothing (`query_views_log`); before it, and on a fresh
install, the edge is there. Reproduced every time with these two migrations; not
reproduced with a minimal schema (plain / CTE / subquery-on-target MVs, an `ALTER` of
the target between, a second MV dropped without `SYNC` and its target dropped with
`SYNC`). `ALTER TABLE … MODIFY QUERY` with the same query does not restore the edge;
`DROP TABLE … SYNC` + `CREATE` does, and the edge survives a later `DROP … SYNC`.
Consequences: the refresh check "an MV that fires on no table" (SCHEMA_REFRESH.md); the playbook
drops an MV with `SYNC` before re-creating it.

### An insert through views is not atomic (2026-12-05)

On 26.3 and 25.5 (single): `src` with two MVs, one copying `s` into `good`, one casting
`s` to `UInt64` into `bad`; `INSERT INTO src VALUES ('')` fails (code 32), yet the row
stays in `src`, and in `good` when its MV was created first. The views fire in the order
they were created; after a restart of the server in another one (in the runs, the
descending order of their names; not proven), so two databases with the same objects
created in another order keep different rows of a failed insert. With
`materialized_views_ignore_errors = 1` the insert succeeds, the failing MV skips the
whole block (no row of it in `bad`, also the rows it could cast), the others and the
views on their targets write, in either order. The setting does not hide an error of the
table inserted into (25.5, 26.3, 26.10: a `CHECK` constraint, code 469; a value it cannot
parse, code 6): the insert fails and writes nothing, also into the views. Consequence: the
data step of the corpus inserts with that setting (CORPUS.md, step 7); a failed insert
into a table with views is no proof that nothing was written.

### Streams and their views (H13a, 2026-11-10)

Probed by hand on 25.5, 26.3 and 26.10 and kept by `TestStreamFacts`
(`flow_integration_test.go`, the PR matrix). The stream is FileLog over JSONEachRow
files in `user_files`; Kafka checks its views by the same rule (`StorageKafkaUtils.cpp`
`checkDependencies` on 25.5, `DatabaseCatalog::getReadyDependentViews` on master, used
by both engines).

- **A stream reads as soon as every view it has is ready, so it starts with the first
  one.** Two views created one after the other: with no pause both got all 100 000 rows
  (a race won), with 0.5 s or 3 s between them the second got nothing (25.5). A view
  cannot be created before its source. Rule `one_view_per_stream`.
- **A view whose target is gone holds the stream**: nothing is read while it exists,
  every view gets every row once it is dropped (25.5, 26.10). The server checks only
  that the target exists, so a view `TO` a dropped table is a gate (DESIGN, "Order",
  considered for v0.2).
- **A view whose target is gone fails every insert into its source** with code 60
  (`ignore_materialized_views_with_dropped_target_table` off, the default).
- **`EXCHANGE TABLES` and `CREATE OR REPLACE TABLE` keep the views at the name** (25.5,
  26.3, 26.10). **`RENAME` of a source differs**: up to 26.3 (26.4 per ClickHouse
  #124177) the view stays with the name and fires on a new table of that name; from 26.5
  (#98779; probed on 26.10) `system.tables.dependencies_table`
  of the renamed table lists the view while `SHOW CREATE` of the view still reads the
  old name, and inserts into either table never reach it, with no error. "RENAME moves
  them with the table" (what the source says about applying DDL, below) holds for the
  edge only. Rule
  `rename_of_view_source`.
- **FileLog** needs an absolute path inside `user_files_path` (code 36 otherwise) that
  exists when the table is created ("neither a regular file, nor a directory"); it
  picks up files written after it is created; a FileLog table of another database reads
  the same files from the start (its offsets are its own).

### A paused and a detached stream (M6a, 2026-11-25)

Asked on 26.8, two replicas, for the history of `examples/shop` and the playbook ("Pause
a stream").

- **`ATTACH TABLE IF NOT EXISTS t` of a table that never existed is refused** (code 390,
  `CANNOT_GET_CREATE_TABLE_QUERY`), on every host of `ON CLUSTER`: `IF NOT EXISTS` skips
  an attached table, it does not make the statement a no-op without metadata. A
  migration that detaches and attaches the MV of a stream fails where the MV was never
  created (an environment that skips the stream).
- **`DETACH TABLE … PERMANENTLY` removes the object from `system.tables`**; `ATTACH TABLE
  IF NOT EXISTS` brings it back. `schema/` and `schema.lock` describe what
  `system.tables` lists, so a permanently detached object cannot be modelled: a stream
  off for long is a dropped MV, created again to turn it on.
- **The whole history of `examples/shop` runs down and up** on the cluster of one of 26.8
  (`TestExampleShopHistory`): `EXCHANGE TABLES … ON CLUSTER` of two `ReplicatedMergeTree`
  tables twice, a Kafka table and its MV dropped and created without a broker, `MODIFY
  REFRESH` of an `APPEND` RMV in both directions; the result equals a fresh install.

### Errors of a stream and JSONAsString (EX, 2026-11-27)

Asked of 26.8 (single; the tests run on every release of the matrix):
- **The error columns differ by engine.** In error mode `stream` `_error` and
  `_raw_message` of Kafka are `String`; `_error` and `_raw_record` of FileLog are
  `Nullable(String)`, `NULL` for a good message. So `WHERE _error = ''` drops every good
  message of FileLog, and rule `stream_errors` advises `coalesce(_error, '') = ''`
  (`TestStreamErrorColumns`: a Kafka table is created without a broker and `DESCRIBE …
  SETTINGS describe_include_virtual_columns = 1` lists them; RabbitMQ and NATS connect
  on `CREATE`, so they are not asked).
- **`JSONAsString` matches braces only.** `{"c": }` is a good message; several objects in
  one message, or an array of objects, are a row each; a text that is no object is an
  error (`JSON object must begin with '{'`) with the text in `_raw_record`
  (`TestStreamFacts`). A view that needs valid JSON checks it (`isValidJSON`).
- **A comment between the rows of `VALUES` is refused by 25.5** (`Cannot parse input:
  expected '('`, the format of the rows reads them), accepted by 26.8: a `.sql` of a
  scenario comments above each `INSERT` (`examples/shop`, run on 25.5).
- **A materialized view reads the `MATERIALIZED` columns of the table it fires on:** the
  table computes them for the inserted block before its views fire, whoever inserts
  (`raw_orders` of `examples/shop` parsed each message so until 2026-12-02, 25.5 and
  26.8).
- **`SYSTEM REFRESH VIEW` of a stopped refreshable view does nothing** (its status stays
  `Disabled`): a test refreshes it by `START`, `REFRESH`, `WAIT`, `STOP` (the scenario
  `payments_dedup` of `examples/shop`). An alias of a scalar subquery in `WITH` is seen
  inside a subquery of `WHERE` of the same query (`mark` of `rmv_payments`).

### The rules of M0 (2026-11-24)

Asked of 25.5 and 26.10 (`formatQuery`, `CREATE` in clickhouse-local, FileLog):

- **The commands of a refreshable view take no `ON CLUSTER`.** `SYSTEM REFRESH | WAIT |
  STOP | START | CANCEL VIEW v` and `SYSTEM STOP VIEWS` are a syntax error with the
  clause after the name or after the command; the other `SYSTEM` commands take it after
  the command (`SYSTEM SYNC REPLICA ON CLUSTER c t`). Rule `on_cluster` does not ask for
  it there (`TestOnClusterVerbs`).
- **Settings of the streaming engines are checked before the broker.** A misspelled
  setting of Kafka, RabbitMQ, NATS or FileLog is `UNKNOWN_SETTING` before any
  connection, so the names are pinned without a broker: `kafka_skip_broken_messages`,
  `rabbitmq_skip_broken_messages` and `nats_skip_broken_messages` exist, FileLog has no
  `skip_broken_messages` (`TestStreamSettingNames`).
- **In error mode `stream` a bad message is a row of defaults.** A message the format
  cannot parse reaches every view of the stream as a row of the default values of its
  columns (`0`, `''`) with the error in `_error` (`NULL` for a good one). A view that
  does not read `_error` writes it into its target with no error; rule `stream_errors`
  asks each view of such a stream to read `_error` (`TestStreamFacts`).

### The rules of M0b (2026-11-24)

Asked on 26.10 (single); the test runs on every release of the matrix.

- **Invalid UTF-8 in a literal is executed and stored as bytes**: `CREATE TABLE … COMMENT
  'caf\xe9'` (Latin-1) succeeds and `hex(comment)` is `636166E9`. Rule `file_encoding`
  is a warning, not a project error (`TestMigrationsTheFileRulesWarnOf`).
- **A migration with no statement in its Up section is journaled as executed**, like any
  other (ModHouse, not the server; rule `empty_migration`, same test).
- **A materialized view on the target of a refreshable view without `APPEND` receives
  nothing**: the refresh writes a new table and exchanges it with the target. After the
  first refresh of `REFRESH EVERY 1 HOUR TO snap` the target has the rows and the
  target of a view on `snap` is empty; with `APPEND` both have them (rule
  `mv_on_replace_rmv`, `TestReplacingRefreshFiresNoView`).
- **A table without a database in the `QUERY` of a ClickHouse source of a dictionary is
  looked up in the default database of the user of the source**, whatever the current
  database of the session that loads it and also when the source has `DB`: the load
  fails with `UNKNOWN_TABLE` (code 60, "Maybe you meant db.src?"), and
  `loading_dependencies_database` says `default`. It loads for a user whose default
  database holds the table. `TABLE 'src'` without `DB` is the dictionary's database
  (rule `dict_query_qualified`, `TestDictionaryQueryDatabase`).
- **A Kafka table is created without a broker** and its DDL keeps the broker list, the
  topics and the group as written, in `SETTINGS` or as the arguments of the engine (rule
  `duplicate_stream_group`, `TestKafkaSourceAsPrinted`). That two tables of one group
  share the messages is Kafka's behaviour; the CI has no broker.

### The text of a result over HTTP (T, 2026-11-24)

Asked on 25.5 and 26.10 (single) and under the profile of `SERVER_CONFIG=odd`; the test
runs on every release of the matrix (`TestOutputText`, `internal/modtest/testdata/output`).

- **The defaults print a tuple differently**: in `CSVWithNames` 25.5 prints a tuple
  column as one header and several data columns, 26.10 as several headers and several
  data columns (`tup.1`, `tup.2`). With
  `output_format_csv_serialize_tuple_into_separate_columns = 0` both print one column
  `(1,'a',NULL)`.
- **The defaults quote the 64-bit integers inside a `JSON` column on 25.5**
  (`"d":["1","2"]`), not on 26.10; `output_format_json_quote_64bit_integers = 0` prints
  numbers on both. A `/` inside JSON is printed as `\/` by default on both.
- **`DESCRIBE` prints a nested type on several lines by default** on both releases
  (`Tuple(\n    a UInt8,\n    b Tuple(…`); `print_pretty_type_names = 0` prints one line.
- **A profile changes the text**: delimiter, `NULL`, CRLF, `date_time_output_format =
  iso`, `bool_true_representation`, trailing zeros of decimals all come from the profile
  unless the request sets them. With the settings of TESTS_FORMAT.md ("Output") 25.5,
  26.10 and the profile `odd` print the same bytes for integers to 256 bits, `Decimal`,
  floats with `nan` / `inf`, strings with quotes and line breaks, `FixedString`, dates,
  `DateTime` with and without a time zone, `DateTime64`, UUID, IP, `Enum`,
  `LowCardinality`, `Nullable`, `Array`, `Map`, `Tuple`, `JSON`, `Variant`, `Dynamic`,
  `Point`, `LineString`.
- **`NULL` and the string `\N` differ in CSV**: `NULL` prints unquoted `\N`, the string
  prints quoted `"\N"`.
- **A query failing in the middle of its result** (`throwIf` at row 300000 of a million)
  answers 500 with `X-ClickHouse-Exception-Code: 395` under `wait_end_of_query = 1` on
  both releases.
- **compatibility 24.8 turns `Variant` off** as it does `JSON` and `Dynamic`
  (`enable_variant_type = 0`, code 44).

### The queries of consumers (CT, 2026-11-28)

Probed on 26.8 and 25.5 (single, the profile `odd`) through clickhouse-client and the Go
driver; the contracts of consumers rest on them (TESTS_FORMAT.md, "Contracts of
consumers"; `TestConsumerContracts`, `TestPublicTested`, `TestExampleShopConsumer` on the
matrix).

- **`DESCRIBE` of a query with an unset parameter fails** (`{id:UInt64}`: code 456,
  `UNKNOWN_QUERY_PARAMETER`); with any value it gives the columns.
- **`toString(defaultValueOfTypeName('<type>'))` is a value the parameter accepts** for
  numbers, `Decimal`, `Date`, `DateTime64`, `String`, `LowCardinality`, `Nullable`
  (`\N`), `Array`, `Map`, `Tuple`, `Enum`, `UUID`, `IPv4`, `Bool`.
- **`system.query_log.tables` of a `DESCRIBE` of a query of a view** lists the view and
  the tables under it with the analyzer; with the analyzer off (25.5, `odd`) it lists no
  table of a `DESCRIBE`.
- **With the analyzer off a query parameter as an argument of a parameterised view is
  refused** (`v(from = {from:Date})`: code 38, "value 0 cannot be parsed as Date"), also
  in a `SELECT`; the analyzer accepts it.
- **On 25.5 the native protocol refuses a query parameter named like a setting**
  (`limit`, `max_threads`: code 26, "Cannot parse quoted string"), even in `SELECT 1`
  that does not use it; 26.8 accepts it.

### What the source says about applying DDL (2026-11-08)

- **Kafka commits offsets after the insert into all its MVs and does not consume while
  it has no view, or any MV is detached or lacks its target** (`StorageKafka.cpp:613-690`,
  `:769-776`; `tests/integration/test_kafka_bad_messages/test_mv_target_missing.py`;
  `system.kafka_consumers.dependencies` / `missing_dependencies`, event
  `KafkaMVNotReady`, 25.12). `DROP MV … SYNC` → change the target → `CREATE MV` resumes
  from the committed offset with no loss **only when the Kafka table has one MV**:
  siblings keep committing and a re-created MV misses the gap. Delivery is at least once
  (a failing MV repeats the cycle, siblings get duplicates). Use (H13): the test of the
  order; a rule or warning on dropping one of several MVs of a Kafka table. New. **H13a:**
  the same holds on a fresh install — the stream starts with the first of its views in
  the tail and the later ones miss the backlog (reproduced with FileLog on 25.5); rule
  `one_view_per_stream` refuses several views of a stream, which covers the drop too
  ("Streams and their views", 2026-11-10).
- **`SYSTEM PAUSE | STOP | START <table>` for Kafka, RabbitMQ, NATS, S3Queue and
  `… ALL BACKGROUND`** (26.7, #107476; `docs/…/system.mdx:925-990`): pause lets the
  in-flight insert commit; the state is lost on restart. Before 26.7: the order above or
  `MODIFY QUERY` ("without interrupting ingestion", `alter/view.mdx:10`). New.
- **An MV whose target is missing makes every `INSERT` into its source fail** (code 60);
  a dropped MV is skipped silently (`InsertDependenciesBuilder.cpp:1464-1476`;
  `ignore_materialized_views_with_dropped_target_table` overrides). Drop the MV before its
  target; never `DROP` + `CREATE` a target producers write through. New.
- **`EXCHANGE`, `CREATE OR REPLACE TABLE`, `REPLACE TABLE` keep source → MV edges on the
  name; `RENAME` moves them with the table** (`InterpreterRenameQuery.cpp:160-215`;
  tests `04235_…`, `04240_…`). Edges were lost by #98779 and restored by #105029 (both in
  the 26.5 changelog; window unclear). A matrix test (H13). New. **H13a:** `EXCHANGE` and
  `CREATE OR REPLACE` keep them on 25.5 – 26.10; `RENAME` moves the edge on 26.10 only,
  and there the view still reads the old name, so neither table fires it (`TestStreamFacts`;
  the playbook forbids `RENAME` of a source; rule `rename_of_view_source`).
- **`CREATE OR REPLACE MATERIALIZED VIEW` exists from 26.5** (#100539); with `POPULATE` it
  left the new view unsubscribed (silent loss) until 26.3.21 / 26.6.4 / 26.7 (#108728).
  Plain `POPULATE` is atomic from 26.8 (`materialized_views_populate_atomically`), only on
  the local insert path in an Atomic database. New.
- **`SETTINGS allow_non_metadata_alters = 0` tells before running whether an ALTER is
  metadata-only** (refuses rewrites and mutations, MergeTree family;
  `Settings.cpp:6569-6600`, test `01413_allow_non_metadata_alters`; the covered list grew
  over releases). Use: classify migration statements in the scratch install. New.
- **A refreshable MV without `APPEND` refreshes through a temporary table and `EXCHANGE`**
  (`StorageMaterializedView.cpp:861-881`, `create/view.mdx:268-270`): MVs reading its
  target never fire. `MODIFY QUERY` is refused for `APPEND INCREMENTAL`. New.
- **Deterministic comparison of two installs (H13):** an MV aggregates each block
  separately and Kafka block boundaries depend on timing — compare finalized / `FINAL`
  aggregates, exclude order-sensitive functions (`any`, `groupArray`, ties of `argMax`);
  readiness: `system.kafka_consumers` offsets against the broker's end offsets; RMVs:
  `SYSTEM REFRESH VIEW` + `SYSTEM WAIT VIEW`, then `SYSTEM STOP VIEWS`. Refines.
- **Distributed DDL:** entry format 5 keeps `initial_query_id`; the outcome per host is in
  `clusterAllReplicas(system.query_log) WHERE initial_query_id = …` (sturdier than
  `log_comment`). Queue entries expire (`distributed_ddl.task_max_lifetime` 7 days,
  `max_tasks_in_queue` 1000): a host down longer never runs the task — `verify` catches
  it. Statement order on a host is guaranteed with `distributed_ddl.pool_size = 1` only.
  `ignore_on_cluster_for_replicated_database` from 26.1. Refines.
- **Kafka with Keeper offsets** (`kafka_keeper_path`, experimental) removes its Keeper
  path when its last replica drops (`StorageKafka2.cpp:636`): re-creating it does not
  resume. New.

## 5. Clusters, replication, Keeper

### A replica down during ON CLUSTER DDL, a Kafka backlog (2026-11-07)

On 25.5 (cluster of two; ModHouse `TestPartialOnCluster`):

- With one replica stopped, an `ON CLUSTER` statement runs on the other one and the
  initiator fails after `distributed_ddl_task_timeout` with code 159 ("is not finished
  on 1 of 2 hosts … They are going to execute the query in background"); the task
  stays in the queue and the stopped replica executes it when it comes back, before it
  answers the next task. A re-run of the same idempotent statements then succeeds (in a
  loop: the replica answers queries before it has caught up with the queue).
- A Kafka MV over a topic with a backlog writes its first block after
  `stream_flush_interval_ms` (7.5 s by default), not when it is created: an object
  created a few seconds after the MV still sees the whole backlog. A data test of the
  install order must wait for consumption to see a loss.
- A refreshable view that calls a parameterised view as `db.pv(…)` is printed with the
  database (`db`.pv( on 25.5, `db.pv`( from 25.8); a dump that strips it as an own-
  database qualifier writes back the bare call that never refreshes on 25.5 (fixed: the
  dump keeps it as `${database_var}.pv(`).

### Reading the distributed DDL queue (H13b, 2026-11-11)

Probed on a 25.5 cluster of two (`docker/cluster`): six sessions sent 3 000 `ON CLUSTER`
statements while another read the queue in a loop.

- **`system.distributed_ddl_queue` fails while old tasks are removed.** Once the queue
  passed `distributed_ddl.max_tasks_in_queue` (1 000), 45 of 97 reads failed with
  `KEEPER_EXCEPTION` (999) "Transaction failed (No node)" for 16 s — each time on another
  node (`…/query-N`, `…/query-N/active`, `…/query-N/finished/ch1:9000`), each really
  gone (`system.zookeeper` no longer listed it). Before the queue was full and after the
  cleanup every read passed, the statements running all the time: the removal, not the
  execution, fails the read. On a loaded machine the cleanup lasts minutes, so retries
  do not help (ci-local: the same tests failed on the same node for minutes).
- **`system.zookeeper` reads past it**: in the same runs no read of the entries
  (`path = '/clickhouse/task_queue/ddl'`, with values) or of their `finished` children
  failed while `system.distributed_ddl_queue` failed 20 times. ModHouse reads the queue
  there (STATE_TABLES.md, "Unknown outcome"); with the queue failing in 8 of 14 reads,
  the tests that had failed passed eight times in a row.
- **An entry** (format version 5): `query:` (escaped), `hosts: ['ch1:9000','ch2:9000']`,
  `initiator:`, `settings:` with the `log_comment` ModHouse sends, `initial_query_id:`;
  under it `active/<host>` while a host runs it and `finished/<host>` once done.
  `distributed_ddl_output_mode = 'none'` still waits for the hosts;
  `distributed_ddl_task_timeout = 0` returns at once.
- The path of the queue (`distributed_ddl.path`) is not readable through SQL
  (`system.server_settings` has no such row): `topology.ddl_queue_path`.

### RMVs in a separate `Replicated` database (2026-11-11)

The question: a user restored a cluster from a schema dump taken on one replica and lost
the APPEND RMVs that lived on the other one (created without `ON CLUSTER`, policy
`replicas: one`). Can the RMVs move into a small `Replicated` database of their own,
writing `TO` tables of the existing Atomic database, without changing that database?

Probed on 26.3.62 and 25.5.11, `docker/cluster` (one shard, two replicas, ClickHouse
Keeper of the same release). Model: Atomic database `r` with `ReplicatedMergeTree`
tables `src` and `dst` (explicit Keeper path `/clickhouse/tables/{shard}/r/<name>`);
`CREATE DATABASE rmv ENGINE = Replicated('/clickhouse/databases/rmv', '{shard}',
'{replica}')`; `CREATE MATERIALIZED VIEW rmv.m REFRESH EVERY 5 SECOND APPEND TO r.dst AS
SELECT now64(3) AS ts, hostName() AS h, count() AS c FROM r.src` — one row per refresh
with the replica that ran it.

- **Refreshes are coordinated with the target in another database.** 10 refreshes gave
  10 rows in 10 five-second slots, run by ch1 and ch2 in turn; `system.view_refreshes`
  on both replicas shows the same `last_refresh_replica`. The control, the same RMV in
  `r` created `ON CLUSTER`, wrote 20 rows in the same 10 slots (each replica its own).
  This matches the docs of `CREATE VIEW`: coordination through Keeper in a `Replicated`
  database; `SETTINGS all_replicas = 1` (APPEND only, fixed at creation) turns it off.
- **A replica down**: the other one refreshes from the next slot, no gap.
- **A replica reinstalled, Keeper kept**: on the empty replica `CREATE DATABASE rmv`
  fails with `REPLICA_ALREADY_EXISTS` (253, "Replica ch2 of shard 01 of replicated
  database … already exists", host ID differs), as `CREATE TABLE` of each
  `ReplicatedMergeTree` does. After `SYSTEM DROP DATABASE REPLICA 'ch2' FROM SHARD '01'
  FROM DATABASE rmv` (and `SYSTEM DROP REPLICA 'ch2' FROM TABLE …` for the tables) run on
  the live replica, `CREATE DATABASE rmv` on the new one pulls `rmv.m` from Keeper at
  once — before `r.dst` exists on it (a dump creates databases first). The dump's own
  `CREATE MATERIALIZED VIEW rmv.m` then fails with 57 `TABLE_ALREADY_EXISTS`, harmless.
  With the other replica stopped, the restored one refreshes alone.
- **The whole cluster reinstalled with Keeper**: the dump (`SHOW CREATE DATABASE` +
  `create_table_query` of one replica) applied on each replica in turn works; on the
  second the RMV's `CREATE` fails with 57 (it came through the database). Result: the
  RMV on both replicas, one row per slot. A dump of any replica contains the RMV, and
  applying it to every replica does not duplicate it (unlike an RMV created on one replica
  of an Atomic database: applied to every replica, it would refresh on each).
- **DDL**: `ALTER TABLE rmv.m MODIFY QUERY …` and `DROP VIEW` from either replica reach
  both. `ON CLUSTER` inside the database is refused (code 80, "It's not initial query").
- **Non-APPEND RMV** (`REFRESH … TO r.snap`, replace mode) with a target that has an
  explicit Keeper path: every refresh fails with 253 `REPLICA_ALREADY_EXISTS` for
  `/clickhouse/tables/01/r/snap/replicas/ch1` — the temporary table of the refresh copies
  the target's path. Not tried with `{uuid}` in the path.
- **25.5 with ClickHouse Keeper 25.5 defaults**: `CREATE MATERIALIZED VIEW` in the
  `Replicated` database fails with `KEEPER_EXCEPTION` (999) "Connection loss" from a
  Keeper multi-request in `RefreshTask::create`; the Keeper log has no error at
  `warning`. `ReplicatedMergeTree` tables and the database itself are created fine.
  With `<feature_flags>` `check_not_exists`, `create_if_not_exists`, `multi_read`,
  `filtered_list` set to 1 in `keeper_server`, the RMV is created and coordination and a
  replica down behave as on 26.3. Which flag is needed was not narrowed down; with
  Apache ZooKeeper the operations may not exist at all (not tried).

What follows for a project: APPEND RMVs need no single-replica placement if they live in
a `Replicated` database of their own; the main database stays Atomic. The restore
runbook needs `SYSTEM DROP DATABASE REPLICA` next to `SYSTEM DROP REPLICA` when a replica
is reinstalled with Keeper kept, and the post-restore check becomes "the RMV on every
replica, `exception` empty in `system.view_refreshes`". ModHouse does not support it yet:
one database per project, and a `Replicated` database is refused by preflight (ROADMAP,
Later).

### The marker of a statement on every host (M2, 2026-11-25)

Asked on a 2×2 cluster of 26.10; `TestDeployFailureGuide` runs on every release and
topology of the matrix. A migration of five statements: `CREATE TABLE … ON CLUSTER` of a
`ReplicatedMergeTree`, an `INSERT`, `ALTER TABLE … ON CLUSTER … UPDATE` (a mutation that
fails), a `SELECT throwIf(1)`, a statement after it; the first probe had `ADD COLUMN` in
place of the `UPDATE`.

- **The `log_comment` of the initial query reaches every host**: the queue entry keeps
  it in its settings, and the query each host runs from the queue (`is_initial_query =
  0`) logs it in its own `system.query_log`. Read with
  `clusterAllReplicas(<cluster>, system.query_log)`.
- **An `ALTER` of a replicated table `ON CLUSTER` is run by one replica of each shard**
  (a different one from run to run); the other replicas get it from the replication log
  and have no row of it. A missing row on a host proves nothing.
- **A failed statement** is `ExceptionWhileProcessing` on the host that ran it; a
  statement never sent has no row.
- **An `INSERT` logs two rows on 26.10**: `query_kind` `Insert` and `AsyncInsertFlush`
  (`async_insert` is on by default since 26.8, `wait_for_async_insert = 1` answers after
  the flush), both with the marker.
- **`currentDatabase()` in the query of `clusterAllReplicas` is the remote default
  database without the analyzer** (25.5 under the profile `odd`, `enable_analyzer = 0`):
  a filter on it drops the rows of the other hosts. With the analyzer (26.10) it is the
  initiator's. A query over the logs of all hosts names the database.

### A `Replicated` database on two shards (M7, 2026-11-25)

Probed on 25.5.11, 26.3.62 and 26.8.36, `docker/shards` (two shards of two replicas,
ClickHouse Keeper of the same release). `CREATE DATABASE r ON CLUSTER ModHouse ENGINE =
Replicated('/clickhouse/databases/r', '{shard}', '{replica}')`; the schema of GitLab
(`db/click_house/main.sql`, MIT: 149 tables, 60 MVs of which 3 `APPEND` RMVs, 7
dictionaries, no `ON CLUSTER`, no Keeper arguments, plain `*MergeTree` engines) applied
on one replica.

- **The database names a cluster of its own** in `system.clusters` (the name of the
  database, every replica with `database_shard_name`, `database_replica_name`,
  `is_active`, `replication_lag`, `recovery_time`; on 25.5 too), readable from any
  replica for all of them. `system.database_replicas` has the local `log_ptr` /
  `max_log_ptr`. `clusterAllReplicas('<database>', …)` fails with 516 unless the
  database has `cluster_username` / `cluster_password` settings: a reader of every
  replica keeps the cluster of `remote_servers`.
- **A statement is applied by every replica from the log of the database, in its
  order.** A replica stopped during three statements (a `CREATE`, an `ALTER` of it, a
  second `CREATE`) shows `is_active = 0`, `replication_lag = 3`; started again, it runs
  them in order and its lag is 0. A statement issued later does not overtake an earlier
  one on a lagging replica, so a run need not wait for an inactive replica.
- **Output modes:** with `throw` the initiator waits `distributed_ddl_task_timeout` for
  a replica that has just stopped (its session not yet expired) and fails with 159 ("is
  not finished on 1 of 4 hosts … going to execute the query in background"); with
  `throw_only_active` it answers at once once the replica is inactive, the replica
  listed `QUEUED` in the result. In both the statement stays in the log and is applied
  later.
- **`ON CLUSTER` inside the database is refused** (80, "It's not initial query. ON
  CLUSTER is not allowed for Replicated database") unless
  `ignore_on_cluster_for_replicated_database = 1` (missing on 25.5, present on 26.3).
- **Explicit Keeper arguments of a `Replicated*MergeTree` are refused** (36) unless
  `database_replicated_allow_replicated_engine_arguments = 1` (per query works). The
  default path is `/clickhouse/tables/{uuid}/{shard}` (`default_replica_path`), one per
  shard; `create_table_query` shows the arguments. A table with the path
  `/clickhouse/tables/{cluster}/r/v` has one path for the four replicas: a row inserted
  on shard 2 is read on both replicas of shard 1. A `KeeperMap` table is shared by the
  four replicas the same way.
- **Plain `*MergeTree` engines are created on every replica, each with its own data**
  (`database_replicated_allow_only_replicated_engine = 0`, 1 on Cloud).
  `system.table_engines.supports_replication` is 1 for the `Replicated*` engines, 0 for
  the others (25.5 too).
- **An `APPEND` RMV refreshes once per shard and slot**, the replicas of the shard in
  turn (`last_refresh_replica`), on 26.3 and 26.8.
- **A replace-mode RMV on more than one shard loses its data.** Each shard refreshes in
  the same slot and swaps the target with its temporary table by `EXCHANGE TABLES`
  through the log of the whole database: two exchanges per slot (log entries 305 and
  306, 311 and 312, …) applied on every replica, so the target is empty on one shard or
  both (26.3, 26.8). In a database of one shard (two replicas) the same RMV keeps the
  refreshed rows.
- **25.5: `CREATE MATERIALIZED VIEW … REFRESH` fails with 999 "Connection loss"** in a
  `Replicated` database, as found on 2026-11-11; the GitLab schema stops at its first
  RMV. The one Keeper feature flag needed is `create_if_not_exists`
  (`check_not_exists` alone does not help). The server lists the flags of its session in
  `system.zookeeper_connection.enabled_feature_flags` (25.5: `FILTERED_LIST`,
  `MULTI_READ`; 26.8: twelve, `CREATE_IF_NOT_EXISTS` among them).
- **26.8 refuses the GitLab schema as it is** (36: plain columns outside the sorting key
  of an `AggregatingMergeTree`, MergeTree setting `allow_dimensions_outside_sorting_key`,
  as Umami); 26.3 installs it in about 20 seconds on two shards.
- **A scratch database:** `CREATE DATABASE s ON CLUSTER r ENGINE =
  Replicated('/clickhouse/databases/s', …)` (the cluster of the database works for
  `ON CLUSTER` of a database, unlike for `clusterAllReplicas`) creates it on the four
  replicas; `DROP DATABASE s ON CLUSTER r SYNC` removes its Keeper path and those of its
  tables.

### A run under faults (H16, 2026-11-26)

26.10 on the cluster of two shards of two replicas, Keeper in a container of its own,
`docker compose pause` of Keeper or of a server (the process keeps its connections and
answers nothing), `TestFaults` (`e2e/fault_e2e_test.go`).

- **`KILL QUERY` of a statement `ON CLUSTER` while it waits for a paused server**
  answers the client with `QUERY_WAS_CANCELLED` (394); the task stays in the queue and
  runs on the paused server when it is back. The statement may have run: K14.
- **A statement `ON CLUSTER` sent while Keeper is paused** answers `KEEPER_EXCEPTION`
  (999) after about 50 s; whether its task reached the queue is not said: K14.
- **A read through `clusterAllReplicas` with a server paused** answers
  `ALL_CONNECTION_TRIES_FAILED` (279) after about 25 s (three tries of 5 and 10 s):
  preflight reads every replica, so a run refuses before it applies anything: K15.
- **A quorum insert into a replicated table while Keeper is paused** does not answer
  within 90 s; a write of the journal is bounded by ModHouse (as long as the lock holds,
  revised 2026-11-26 from 30 s): K16.
- **A strict `ALTER TABLE … DELETE` of a KeeperMap table while Keeper is paused** does
  not answer within 30 s: the release of the lock is bounded (10 s, repeated while the
  server restarts) and a lock left behind is taken over after `lock.ttl`.
- **A canceled `SELECT sleep(3)`** stays in `system.processes` until its sleep ends: the
  cancel of the client does not interrupt it.
- **The replicated topology on 25.5** (no Keeper flag `create_if_not_exists` by
  default): the suites of the replicated topology run there too (group `full`), the
  refreshable view left out of their schema and refused by preflight
  (`TestReplicatedRefusals`, "refreshable view without the Keeper flag").

### Databases of one cluster share the queue of distributed DDL (stands, 2026-11-26)

Probed on 26.10.3.7 (two shards of two replicas) and 25.5.11.15 (cluster), 26.10.3.7
(two `Replicated` databases on the same servers). A long `ON CLUSTER` statement in
database `pa` (`CREATE TABLE pa.slow ON CLUSTER … ENGINE = Memory AS SELECT
sleepEachRow(1) FROM numbers(6) SETTINGS max_block_size = 1`, about 6 s on every host),
and one second later a quick one in database `pb` (`CREATE TABLE pb.quick ON CLUSTER …`):

| Setup | `distributed_ddl.pool_size` | the quick statement of `pb` took |
|---|---|---|
| cluster, 26.10 | 1 (the default of the server) | 6 s: it waited for `pa` |
| cluster, 25.5 | 1 | 5 s: it waited for `pa` |
| cluster, 26.10 | 8 (the test bed of ModHouse) | 0 s |
| `Replicated` databases, 26.10 | 1 | 0 s, while `pa` took 12 s |

- The queue of distributed DDL is one per cluster and each host runs `pool_size` of its
  tasks at a time, 1 by default (`config.xml`: `<!-- <pool_size>1</pool_size> -->`).
  With the default, the `ON CLUSTER` statements of the databases of one cluster run one
  after another on every host: a long statement of one stand delays the others, which
  may then hit `distributed_ddl_task_timeout`. ModHouse sends the next statement of a
  run only after the previous one finished on every host, so the order within a run
  does not depend on `pool_size`.
- A `Replicated` database applies its DDL through its own log, not through the queue of
  the cluster: its stands do not wait for each other.
- `distributed_ddl.*` is listed in `system.server_settings` on 26.10, not on 25.5.
- The clusters of the test bed of ModHouse set `pool_size` 8 (`docker/*/cluster.xml`),
  so that tests in parallel databases do not wait for each other.

## 6. Releases and tests

### The releases of the new matrix (2026-11-06)

Versions: 25.5.11.15, 26.3.62.3, 26.8.36.3, 26.9.27.3, head 26.11.1.1449 (the matrix of
DESIGN.md, "Support").

- **The probes of the two addenda above give the same results on all of them** as on
  26.10: dictionary-name rules (codes 43 / 44; on head the code-44 message reads
  "Arguments of function dictHas do not match its signature"), the `DESCRIBE` probe of
  `Merge` / `joinGet` / `Buffer` / `remote()`, `query_views_log`, `system.dictionaries`,
  `system.functions`, RMV refresh at creation; `SYSTEM WAIT VIEW` works on 25.5. Error
  codes are stable, messages are not: match codes, never text.
- **`target_table` / `target_database`** in `system.tables`: from 26.8 (absent on 26.3).
- **Analyzer:** `enable_analyzer` / `allow_experimental_analyzer` become obsolete on
  26.9. Turning the analyzer off (`SETTINGS allow_experimental_analyzer = 0` in a query
  or a view, or `enable_analyzer = 0`):

  | ≤ 26.8 | 26.9 | 26.10 | head (26.11) |
  |---|---|---|---|
  | works | **refused**, code 452 "the analyzer is mandatory since v26.9" | accepted, stored as `= true` | accepted |

  `EXPLAIN QUERY TREE` of a query with the analyzer off still fails with code 48 on
  26.3 / 26.8.
- **WINDOW VIEW:** code 344 (experimental, disabled) on 26.3 / 26.8; gone from 26.9 (code 62).
- **RMV `DEFINER … SQL SECURITY DEFINER`** in `SHOW CREATE` on every 26.x.
- **head:** a query parameter guessed with a `now()` cast for a `UInt32` argument
  (`users_p32(from = {from:UInt64} - 100)`) fails with code 457 in `EXPLAIN QUERY TREE`
  (guess 22 of GUESSES.md; the code goes away in H3).

### What the source says about releases and tests (2026-11-08)

- **Newer releases refuse some `CREATE`s older ones accepted (existing tables still
  load):** empty `ORDER BY` of Replacing / Collapsing (25.12); dotted identifiers in
  default expressions need backticks (25.8); `LIVE VIEW` (25.11), `Lazy` database (26.1),
  `hypothesis` index (26.3) removed; a tuple element named `null` (26.5); nested Dynamic /
  Variant in a `minmax` index (26.6); `SOURCE(LIBRARY)` (26.8); `WINDOW VIEW`,
  `runningConcurrency` in a sorting key, `CREATE TABLE … AS mergeTreeIndex()` (26.9);
  duplicate `CONSTRAINT` names (26.10). Umami on 26.8 was one case. Use: cases for "lock
  written on 25.5, install on 26.10" (H14), the advice of H12 to run zone 2 on the target
  version. New.
- **`system.settings_changes`** (`type` Session / MergeTree, `version`, `changes`) is the
  public form of the settings history (the source now keeps it next to each setting, so
  read the table, not `SettingsChangesHistory.cpp`). ModHouse can list the defaults changed
  between the release a schema was written on and the server. `compatibility` covers
  MergeTree table settings too (`MergeTreeSettings.cpp:909-919`), so `compatibility='24.8'`
  in the `odd` profile changes table defaults. New.
- **Feature gates are wider than `allow_experimental_*`** (`enable_json_type`,
  `enable_full_text_index`, `enable_<codec>_codec` — `allow_experimental_codecs` enables
  nothing from 26.9): use the `tier` column of `system.settings` /
  `system.merge_tree_settings` / `system.codecs`. Error codes to explain (H12):
  344 `SUPPORT_IS_DISABLED` (the setting is named in the message), 115 `UNKNOWN_SETTING`
  (a setting of a newer release), 452 / 472 (constraints, `allow_feature_tier`, enforced
  on SQL profiles from 26.10), 225 `NO_ZOOKEEPER`, 489 `INCORRECT_DICTIONARY_DEFINITION`,
  717 `EXPERIMENTAL_FEATURE_ERROR`, 56 / 336 unknown table / database engine. Used (H12):
  every code a `hint:` of the CLI (`server.Explain`), the session settings not of tier
  Production listed with the install of `modhouse check` (nothing listed where `tier` is
  missing).
- **`clickhouse-local` is a no-server oracle for part of a schema:** `CREATE` of
  MergeTree, views, Kafka tables (no broker until read), `CLICKHOUSE` dictionaries;
  macros from `config.d` or `-- --macros.x=v`; `Replicated*` fails with `NO_ZOOKEEPER`.
  Use `--tmp` or a fresh `--path` (the default data directory is persistent);
  `DROP … SYNC` with `--path` hung until 26.9. A possible fast pre-step of
  `modhouse check` (H12) and unit CI; Replicated engines and `ON CLUSTER` stay with the
  real server. Considered in H12 and not taken (DESIGN.md, "Check zones"): zone 2 needs
  the server for the install and the tests anyway.
- **What to copy from ClickHouse's test harness:** the randomiser is mostly about query
  execution, but three parts touch DDL — `session_timezone`, random MergeTree settings
  added to `CREATE … MergeTree`, and a random server-level
  `<merge_tree><default_compression_codec>` (`tests/config/install.sh:292-306`):
  config-level MergeTree defaults are not printed by `SHOW CREATE` and a table picks up
  the current ones on load. The harness itself turns randomisation off for tests that
  read `SHOW CREATE` (`tests/clickhouse-test:2890`). The "Replicated database" run mode
  runs the same tests with `ENGINE = Replicated` (v0.2 topology). Use (H10): the `odd`
  profile gains `add_minmax_index_for_numeric_columns = 1`, a profile with
  `data_type_default_nullable` (A5), a `<merge_tree>` section with a seeded random
  codec. New.
- **ClickHouse's stateless tests as a corpus (H14):** 13,329 `.sql`; excluding `.sh`,
  `.sql.j2` and the tags `zookeeper`, `shard`, `distributed`, `stateful`, `replica`,
  `no-fasttest`, `use-rocksdb` leaves 544 files with an RMV / Distributed / Buffer /
  dictionary / parameterised view, 348 without error markers (RMV 12, Distributed 123,
  Buffer 32, dictionaries 177, S3Queue 0). Pitfalls: most files end with `DROP`s (cut
  them); `SET` must be replayed; `{CLICKHOUSE_DATABASE}` / `currentDatabase()`;
  Distributed tables name the test clusters of `tests/config`; RMV tests are mostly
  `.sh`; strip `-- { serverError … }` statements rather than whole files (counts from
  grep, not runs). Refines H14.
- **Named collections, 26.10:** overriding a stored key (flat `kafka_*` over nested ones)
  needs `SHOW NAMED COLLECTIONS SECRETS`; 26.8: `disable_insertion_and_mutation` stops
  Kafka consumption. New.

## 7. Defects of ModHouse found in the source

Read in the source on 2026-11-08; each one was a part of stage H10, which probed and fixed it.

| # | Defect | Evidence | Status |
|---|---|---|---|
| A1 | **The migration lock is not atomic.** Only the `INSERT` of the lock row sets `keeper_map_strict_mode = 1` (`internal/state/lock.go:132`); the stale-row delete, the heartbeat `UPDATE` and the release `DELETE` (`:164`, `:195`, `:217`) do not. Without strict mode KeeperMap scans the row, then writes or removes it with no version check (`src/Storages/StorageKeeperMap.cpp:268-331`, `:1773-1868`; engine docs `:2038-2066`). Races: B scans the stale row of C, A deletes it and inserts its own, B's delete removes A's row — two installs at once; a heartbeat of an owner that already lost the lock writes back over the new holder's row. A strict `DELETE` is fully atomic from 26.8 only (#112777): before it a missing node fell back to unversioned per-key removes | *checked* (ModHouse code and the ClickHouse source) | fixed in H10 (probed: two holders without strict mode) |
| A2 | **`ALTER … ON CLUSTER` of a `Replicated*` table runs on one replica per shard**; the other replicas get it through replication. With the default `alter_sync = 1` the initiator waits for its own replica only, so "finished on all hosts" does not mean replica 2 has the column. Same for `OPTIMIZE`, `TRUNCATE`, mutations, index DDL; `DROP`, settings and comment ALTERs run on every host. `alter_sync = 2` waits for all replicas, `3` for the active ones (`replication_wait_for_inactive_replica_timeout`, 120 s). ModHouse sets neither `alter_sync` nor `mutations_sync` | `src/Interpreters/DDLWorker.cpp:835-870` (*checked*), `src/Core/Settings.cpp:1217-1230` | fixed in H10 |
| A3 | **The lexer does not know `//` comments.** The server reads `//` as a comment to the end of the line (`src/Parsers/Lexer.cpp:344-353`, `docs/reference/syntax.mdx:65`); `sqlfile.commentLen` knows `--`, `# `, `#!`, `/* */`. `// don't; ok` opens a string at the apostrophe or splits at `;`. The first release that accepts `//` is not verified (one probe: `SELECT 1 // x` on 25.5) | *checked* (both sources) | fixed in H10 (every release of the matrix accepts `//`; goose gets the statements of the lexer) |
| A4 | **Hidden secrets are more than `PASSWORD '…'`, and can be part of a literal.** `SHOW CREATE` hides `kafka_sasl_password`, credentials in URLs (`'https://[HIDDEN]@host/x?X-Amz-Signature=[HIDDEN]'`), JDBC / ODBC / NATS (26.4), DataLakeCatalog (26.7), s3 credentials (26.8), setting values (26.9), HTTP dictionary headers, S3Queue legacy settings, URL passwords (26.10); the server's `query_masking_rules` also rewrite the text, and no session setting turns them off except the display-secrets path. `internal/ddl/canonical.go` treats only `PASSWORD` as hidden: a lock written on 25.5 for such an object does not match on 26.10 (a gap of H6). Proposed token rule: a literal with `[HIDDEN]` matches a literal equal to it with each `[HIDDEN]` as a wildcard | `src/Parsers/IAST.cpp:215-237`, `src/Common/SensitiveDataMasker.cpp:254`; tests `04648_url_secret_masking_forms`, `04510…`, `05233_broker_and_xdbc_credential_masking`, `04628…` | fixed in H10 (26.10 hides URL passwords, 25.5 does not) |
| A5 | **`data_type_default_nullable` applied by `CREATE` but not by `ALTER ADD / MODIFY COLUMN` before 26.10** (#124597): on 25.5–26.9 with that setting, migrations replayed and a fresh install give different types, and `check consistency` reports a false difference. Before 26.6 (#97572) `NOT NULL` columns became Nullable under `ON CLUSTER` or in a Replicated database. Contradicts DESIGN "what `CREATE` does is the environment's (the same on every install)" | `CHANGELOG.md:42` (*checked*), `:4089` | H10: reproduced on 26.8, named a server fact by `check consistency` |
| A6 | **An MV dropped and created again under the same name may lose its source edge on 25.5.** The edge source → MV is kept by **name** (`DatabaseCatalog.cpp:1190`, the UUID cleared in `DDLDependencyVisitor.cpp:192-195`): a late shutdown of the old MV dropped without `SYNC` can remove the edge of the new one. Matches bug #86413 ("an MV might not work if it was created, dropped and created again with the same name"), fixed in 25.9 and backported to 25.6.10, 25.7.6, 25.8.2 — no 25.5 backport in the changelogs of this repository (they stop at 25.5.9). Likely cause of "An MV that loses its source edge on an upgrade path" (2026-11-07); related: #98779 and #105029 (26.5) | `docs/changelogs/v25.6.10.16-stable.md`, `v25.8.2.29-lts.md`, `v25.9.2.1-stable.md`; a repro on 25.5 vs 25.8.2+ settles it | H10: reproduced under load (corpus, 25.5.11); every DROP is synchronous |

### Arguments of parameterised views hidden (26.11+)

Probed on 2026-12-02 on head `26.12.1.1370` and on 2026-12-03 on `26.10.3.7`,
`26.11.8.18` and head; ModHouse handles it since then (docs/spec/SCHEMA_REFRESH.md).
26.11 hides the value of every argument of a call of a parameterised view in the text it
shows, with `format_display_secrets_in_show_and_select = 0`: `pv(n = 10)` becomes
`pv(n = '[HIDDEN]')`. A side effect of ClickHouse #128391: the call looks like an unknown
table function, whose arguments may be secrets. No setting turns it off but the path of
secrets (the server setting `display_secrets_in_show_and_select`, the grant, and the query
setting). 26.10 shows the values.

- **Where:** `SHOW CREATE`, `system.tables.create_table_query` and `as_select`,
  `system.query_log.query` (of the `CREATE` itself too), the text of a server error, and
  `EXPLAIN AST` (`Literal '[HIDDEN]'`). Not `formatQuery`, which prints the arguments
  as given. The server keeps the values: a refresh and a query work.
- **Which calls:** in a view, a materialized view (in a subquery too) and a refreshable
  view; a number, a string, a negative number and an expression alike, each argument as
  one literal (`pe(n = (2 + 3))` on 26.10, `pe(n = '[HIDDEN]')` on 26.11). Not the
  arguments of a known table function (`numbers(10)`). A parameter a view passes on
  (`p1(n = {m:UInt64})`) is hidden too: the text of the view then shows no parameter.
- **The parameters:** `system.tables.parameterized_view_parameters`
  (`Array(Tuple(name String, type String))`, e.g. `[('n','UInt64'), ('dt','Date')]`)
  names them with their types on 25.5, 26.3, 26.10 and 26.11 alike, a view that passes a
  parameter on included; 26.11 does not hide it.
- **What a query reads did not depend on the values in the cases checked** (not a
  fact of the server for every query: GUESSES K23): a view refuses a parameter of
  type `Identifier` ("Both table name and UUID are empty"); `merge(db, {re:String})`
  logs only `_table_function.merge` in `query_log.tables` whatever the value. A
  `DESCRIBE` with `defaultValueOfTypeName('<type>')` for each argument logs the tables
  of the real values (`UInt64`, `String`, `Date`, `Array(UInt64)`); no single value
  without a type fits every type (`NULL`, `0`, `''`, `[]` each fail for some). A
  default the query cannot take fails it: `intDiv(10, {n:UInt64})` with 0, "Division by
  zero". (`dictGet` with a dictionary named by a parameter is refused by modhouse
  anyway: a computed name.)

- **A `String` parameter takes `'[HIDDEN]'` as a value:** `CREATE VIEW c AS SELECT k
  FROM pv(s = '[HIDDEN]')` succeeds on 26.11 (checked 2026-12-04): a file dumped with a
  hidden argument can install, and only the history tells its value.

Before the fix, the `DESCRIBE` of a view copied from `as_select` failed (code 457 for
`UInt64`, 72 for `Float64`), so `schema refresh` failed for an MV over a parameterised
view, and a lock written on 26.10 (`pv(n = 10)`) did not match 26.11.

## 8. Not verified

### From the probes of 2026-11-04/05

- Behaviour on a real multi-node cluster or in a `Replicated` database engine (only Atomic and a single node were tested). Whether `system.tables` dependencies are populated on a replica that loaded metadata from Keeper was not checked.
- Kafka: only CREATE was tested; no reads or consumers, since there was no broker.
- Whether `used_sql_user_defined_functions` is filled for SELECTs that call a UDF directly (not through a view) was not tested. Through a view it is empty.
- `query_views_log` and `system.dependencies`-like tables were not explored beyond the columns listed. No other dependency system table was found by name (`%depend%` was searched only within `system.tables` columns).
- Whether the `system.tables` dependency order is deterministic within a single server process (it changed across restarts and versions).
- The 26.10 behaviour comes from the locally cached `latest` image (26.10.3.7). Other 26.x patch releases may differ.
- `compatibility` was tested only with `'23.8'`.

### From the reading of the source (2026-11-08)

- The first release that accepts `//` comments (A3); whether `query_masking_rules`
  already applied to `SHOW CREATE` on 25.5 (A4).
- Whether the sequence of "An MV that loses its source edge on an upgrade path" (section 4) is bug #86413 (A6).
- Whether a CTE name or an unresolved name creates a phantom referential edge that the
  `DROP` probe of C trips over; the probe across databases and on the cluster scratch.
- Whether `SYSTEM PAUSE <table>` accepts `ON CLUSTER` (`distributed_ddl.*` in
  `system.server_settings`: not on 25.5, section 5, "stands").
- The first release with `system.settings_changes.type`, the `tier` column, and
  `compatibility` over MergeTree settings.
- Whether insert deduplication removes Kafka duplicates after a re-read (probably not).
- What `_error` of Kafka holds for a good message: `String`, so not `NULL`; empty by the
  documentation, not asked without a broker (EX). `coalesce(_error, '') = ''` holds for both.
