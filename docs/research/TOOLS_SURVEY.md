# Tools survey: ordering, comparison, clusters, env values

How other tools that manage ClickHouse schemas, or have to recreate ClickHouse objects, deal
with the problems where modhouse is fragile today: alphabetical order inside a phase, hashing
`SHOW CREATE` text, regex-parsing `EXPLAIN QUERY TREE` for dependencies, closed lists of object
kinds and "external" engines, regex stripping of database prefixes, and reverse substitution of
`${VAR}` values.

Research done November 2026 (updated 2026-11-13: section 14 adds the tools of
[ClickHouse's list of migration tools](https://clickhouse.com/docs/resources/support-center/knowledge-base/tables-schema/schema-migration-tools)
not covered before and what changed in chkit and Atlas). Each claim carries a tag:

- **[src]**: verified in source code (shallow clones; commit list in Sources).
- **[docs]**: taken from official documentation or a README, not checked in code.
- **[inf]**: my inference, not stated anywhere.

Atlas's ClickHouse driver is closed source. Its facts come from the Markdown skill files Ariga
ships in the open `ariga/atlas` repo (`skills/atlas-clickhouse/`) and from atlasgo.io, so they
count as [docs].

---

## Summary table

| Tool | Object order | Desired vs actual comparison | Cluster | Env values | Kinds |
|---|---|---|---|---|---|
| **ClickHouse BACKUP/RESTORE** (server) | dependency graph from the server's own AST visitor, created level by level; cycles produce a warning | n/a (restores verbatim) | `ON CLUSTER` restore coordination; Replicated DB recovery uses the same graph | n/a | tables, dicts, views, MVs, RBAC, UDFs, named collections |
| **clickhouse-backup** (Altinity) | engine/kind priority by regex, then **retry failed CREATEs in passes** | n/a | `restore_schema_on_cluster`; regex rewrites of replica paths | n/a | everything in `system.tables`, plus RBAC, configs, named collections |
| **clickhouse-operator** (Altinity) | none: copies `create_table_query` from peers, retries in passes | n/a | `clusterAllReplicas(system.tables)` → `CREATE … IF NOT EXISTS` on the new replica | n/a | tables, views, MVs, dicts, live/window views, functions |
| **Atlas** (Pro) | own dependency graph (parsed queries, dictionary deps read from the server on 24.1+); `atlas:import` for SQL files | **dev database**: replays the desired state on a scratch server of the same major version, inspects it back and compares models | `mode=cluster` → `ON CLUSTER '{cluster}'`, `SYNC`, `alter_sync=2`; Replicated DB detected; Cloud `Shared*` = OSS | HCL input variables; secret settings never written unless `sensitive=ALLOW` (credentials in engine arguments are) | widest: + UDF, WASM, named collections, users, roles, grants, row policies, settings profiles |
| **chkit** (obsessiondb) | kind rank, then **stable topological sort** over a token-level reference scanner (FROM/JOIN, `db.x`, `dictGet`, MV `TO`, RMV `DEPENDS ON`, dict source) | snapshot diff for the plan; drift canonicalises both sides through the server's **`formatQuerySingleLineOrNull`** | anchored `ON CLUSTER` injection; waits until every replica's `system.columns` shows the change; journal-claim lock (2026-11-11) | TS config (`process.env`) | tables, views, MVs, dictionaries |
| **housekeeper** (Noibu) | fixed kind order (roles → functions → databases → tables → dicts → views), alphabetical within a kind; `-- housekeeper:import` | own participle parser; AST compare of files vs `SHOW CREATE` from a Docker server that replayed the migrations | `ON CLUSTER` injected into dumps | none found | + roles, grants, functions, named collections; no RMV |
| **clickhouse-migrations** (zifter, Python) | dump: topological sort over `system.tables` dependency columns + token-scanned references | **scratch database**: replays the schema file, compares `system.columns` / `SHOW CREATE` of both | `--cluster-name`; dump drops Replicated paths and relies on `default_replica_path` | `${NAME}`, fail on unset, never reversed | tables, views, MVs, dicts |
| **clickhouse-migrations** (VVVi, npm) | file order (numbered files) | none | `--db-engine` (`ON CLUSTER`, `Replicated`) and `--table-engine` for the database and the version table; user SQL as written | `${NAME}` by flag, fail on unset, checksum of the raw file | anything |
| **dbt-clickhouse** | user-declared DAG (`ref`/`source`) | none (rebuilds models) | `cluster` profile → `ON CLUSTER` unless DB engine is Replicated | Jinja `env_var`/`var` | tables, views, MVs (incl. refreshable), dicts, distributed tables |
| **SQLMesh** | parsed from SQL by sqlglot (`find_tables`) + optional `depends_on` | fingerprint of the rendered model vs stored state, not the live DB | `cluster` → `ON CLUSTER`; Replicated DB skips it; `cloud_mode` | macros / env vars | models only (tables/views) |
| **PostHog** | hand-ordered numbered Python migrations | snapshot tests of generated SQL [inf] | no `ON CLUSTER`: sends SQL to chosen hosts by node role / shard | Python settings formatted into SQL; Kafka via named collection | whatever the SQL says |
| **SigNoz migrator** | hand-ordered Go operation list | none | `OnCluster(name)`, `WithReplication()` swaps the engine; waits for DDL queue and mutations | Go options | tables, columns, indexes, projections, MVs |
| goose / golang-migrate / houseplant / Liquibase / Flyway / Sqitch / Alembic | file order (Sqitch: declared `requires`) | none (Alembic: MV target columns only) | version table only (golang-migrate `x-cluster-name`, houseplant `CLICKHOUSE_CLUSTER`, Flyway / Liquibase per shard by default, Sqitch none) | goose `ENVSUB`; houseplant per-env YAML; Sqitch `--param_x` | anything |
| Bytebase | n/a for ClickHouse | schema sync not offered for ClickHouse | – | – | – |
| **chschema** (PostHog, HCL) | Kahn's sort over its own parser's edges, fixed phases | own parser fork on both sides, no apply | per-node dumps grouped by `system.macros`, `{uuid}` masked in Keeper paths | layered HCL per env/role | tables, views, TO-MVs, dicts, named collections; no RMV |
| **Ptah** (Go, multi-DB) | tables → roles → views/MVs (identifier scan) → grants | own parser; shadow database; server canonicalisation for row-policy filters only | none (`ON CLUSTER` refused) | Atlas-style | MergeTree tables, views, inner-engine MVs, RMVs, RBAC; no dicts, Distributed, Kafka |

Postgres contrast: migra/schemainspect read **`pg_depend` + `pg_rewrite`**; pgschema uses
`pg_depend` for functions but **name matching** for views, and replays the desired state into a
temp schema (dev database); sqldef parses both sides with its own parser.

---

## 1. ClickHouse server: BACKUP/RESTORE, startup loading, Replicated database recovery

The server needs a correct creation order in three places: RESTORE, loading tables at startup,
and a `Replicated` database recovering a lost replica. All three use one mechanism.

**Ordering [src].**

- `getDependenciesFromCreateQuery()` in
  [`src/Databases/DDLDependencyVisitor.cpp`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Databases/DDLDependencyVisitor.cpp)
  walks the **parsed AST** of the CREATE query, not its text, and collects the "referential
  dependencies":
  - the MV `TO` target, `AS other_table`, and every table the SELECT of a view or MV reads
    (`WITH` aliases are expanded first);
  - `dictGet*` and `joinGet`, wherever they appear (column defaults included);
  - the engine arguments of `Dictionary(...)`, `Buffer(...)`, `Distributed(...)` and `Merge`;
  - local `remote()` / `cluster()` references;
  - the `CLICKHOUSE` source of a dictionary, including a `QUERY`;
  - the external targets of `TimeSeries` tables.

  The header calls it "best-effort", "does not validate AST". The SELECT of a non-view CTAS
  is skipped on purpose ("executed only once to fill the table").
- [`TablesDependencyGraph`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Databases/TablesDependencyGraph.h)
  computes levels: level 0 has no dependencies, level 1 depends only on level 0, and so on.
  `getTablesSplitByDependencyLevel()` returns one list per level.
- [`RestorerFromBackup::createTables`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Backups/RestorerFromBackup.cpp)
  creates each level in parallel and waits before the next one. Before that,
  `removeUnresolvedDependencies()` drops edges to tables that are neither in the backup nor on
  the server. **Cyclic dependencies only log a warning** ("Will try to ignore that and restore
  tables").
  [`BackupMetadataFinder.cpp`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Backups/BackupMetadataFinder.cpp)
  builds the graph from the CREATE queries stored in the backup.
- The stages run in a fixed order: named collections, access entities (RBAC, with dependency
  resolution of their own), databases, tables by level, then data.
- `DatabaseReplicated::recoverLostReplica`
  ([`DatabaseReplicated.cpp`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Databases/DatabaseReplicated.cpp))
  reads the CREATE statements from Keeper, builds the same graph and calls
  `checkNoCyclicDependencies()`. Unlike RESTORE it throws on a cycle. It then creates level by
  level in a thread pool.
- A separate "loading dependencies" visitor
  ([`DDLLoadingDependencyVisitor.h`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Databases/DDLLoadingDependencyVisitor.h))
  orders startup loading. Its own comment says it is a subset of the referential dependencies:
  dictionary sources, `dictGet` in defaults and TTL, `Distributed`, `Dictionary`, `joinGet`.

**What the server exposes [src].**
[`StorageSystemTables.cpp`](https://github.com/ClickHouse/ClickHouse/blob/HEAD/src/Storages/System/StorageSystemTables.cpp)
shows two kinds of dependency columns in `system.tables`:

- `dependencies_database` / `dependencies_table`: **only the MVs that read from this table**
  (`getDependentViews`, the MV's source table).
- `loading_dependencies_*` / `loading_dependent_*`: the loading graph.

The full referential graph (`getReferentialDependencies` in `DatabaseCatalog.h`) **is not
exposed in any system table**. It shows up only indirectly: `DROP` fails with
`check_referential_table_dependencies` enabled.

So `system.tables` alone does not give: an MV's `TO` target, a plain view's sources, the
JOINed tables of an MV, or view-on-view edges.

**Comparison.** Not applicable; RESTORE replays the stored text. **Kinds:** everything the
server stores, including access entities, UDFs and named collections.

---

## 2. Altinity clickhouse-backup

**Ordering [src].**

1. `getOrderByEngine()` in
   [`pkg/backup/table_pattern.go`](https://github.com/Altinity/clickhouse-backup/blob/HEAD/pkg/backup/table_pattern.go)
   gives each statement a priority from **regexes and string prefixes** on the query text:
   - plain tables: 0;
   - `.inner.` / `.inner_id.` tables: 1;
   - views, MVs, live views and window views: 2;
   - `CREATE DICTIONARY`: 3;
   - `ENGINE = (Kafka|NATS|RabbitMQ|S3Queue)`: 4;
   - `ENGINE = (Distributed|Dictionary|Merge)(`: 5.
2. `restoreSchemaRegular()` in
   [`pkg/backup/restore.go`](https://github.com/Altinity/clickhouse-backup/blob/HEAD/pkg/backup/restore.go)
   then **retries**: each pass tries every remaining CREATE and keeps the failures. It stops
   when a pass makes no progress, after `len(tables)` failures in total, with "please check
   your schema dependencies".
3. MVs and window/live views are restored with `ATTACH` instead of `CREATE`, which skips
   SELECT validation.
4. For `DROP` it can add `SETTINGS check_table_dependencies=0`.

**Cluster [src].**

- `restore_schema_on_cluster` adds `ON CLUSTER`.
- Inside a `Replicated` database, replica-path rewriting is skipped because the database
  assigns UUIDs itself.
- Otherwise, regexes rewrite `Replicated*MergeTree('path','replica')` when the replica already
  exists, and replace the `{uuid}` macro.

**Kinds.** Anything `system.tables` returns, plus RBAC, configs and named collections as
separate restore steps [src: flags of `Restore()`].

**Takeaway.** An engine-priority list plus retry works for a backup tool, but modhouse already
has this fragility: a closed regex list of engines.

---

## 3. Altinity clickhouse-operator (schema propagation to new replicas)

**[src]** [`pkg/model/chi/schemer/sql.go`](https://github.com/Altinity/clickhouse-operator/blob/HEAD/pkg/model/chi/schemer/sql.go):

- Databases: `clusterAllReplicas(cluster, system.databases)` →
  `CREATE DATABASE IF NOT EXISTS … Engine = engine_full`.
- Tables: `clusterAllReplicas(cluster, system.tables)` with
  `show_table_uuid_in_table_create_query_if_not_nil=1`. A regex turns
  `CREATE (TABLE|VIEW|MATERIALIZED VIEW|DICTIONARY|LIVE VIEW|WINDOW VIEW)` into
  `… IF NOT EXISTS`. `.inner*` tables are excluded.
- Functions: from `system.functions.create_query`.
- Distributed tables and their local targets: a second query that extracts the `Distributed(…)`
  arguments from `engine_full` with regexes.

There is **no ordering** beyond "replicated objects, then distributed objects". `ExecHost` runs
with `SetRetry(true)`: `Cluster.exec` in
[`pkg/model/clickhouse/cluster.go`](https://github.com/Altinity/clickhouse-operator/blob/HEAD/pkg/model/clickhouse/cluster.go)
retries the whole list and blanks out the statements that already succeeded, so each retry
only runs the remainder. This is **convergence by retry**, not a graph. UUIDs are preserved so
the new replica joins the same Keeper paths.

`system.errors` is checked for `CLUSTER_DOESNT_EXIST` because Distributed tables, dictionaries
and RMVs can reference a cluster that is not configured yet.

**Takeaway.** The operator trusts the server's own `create_table_query` (version-consistent,
because it comes from the same cluster) and never compares text.

---

## 4. Atlas (ariga), ClickHouse driver

Closed source and Pro-only. Facts are from
[`skills/atlas-clickhouse/`](https://github.com/ariga/atlas/tree/HEAD/skills/atlas-clickhouse) and
[atlasgo.io](https://atlasgo.io/guides/clickhouse). All [docs].

**Ordering.**

- For SQL-file schemas, Atlas runs the statements on the dev database one by one, in
  lexicographic file order. Dependencies are declared with `-- atlas:import`, which Atlas
  sorts topologically ([SQL schema](https://atlasgo.io/atlas-schema/sql),
  [v0.32](https://atlasgo.io/blog/2025/03/10/v032-atlas-ai-sql-imports)). `schema inspect
  --format '{{ sql . | split | write }}'` writes one file per object with the `atlas:import`
  lines already filled in. So Atlas derives the graph once and then persists it in the files.
- For planning, Atlas has its own graph:
  - "orders dictionaries after the tables, views, and named collections their source reads,
    and drops a dictionary only after the tables and views that call it, such as a `dictGet`
    in a column default";
  - "Dictionary dependencies on tables read from the server: 24.1" (`references/dev-database.md`;
    the sentence on guessing them below 24.1 was removed from the skill on 2026-11-05);
  - view dependencies: the skill now says only "check that the plan recreates the view, and
    recreate it by hand when it does not" (the earlier "a query it cannot parse is not
    recreated" was removed on 2026-11-05);
  - WASM modules come before their functions, named collections before their users.
- [inf] The 24.1 threshold matches the `loading_dependencies_*` columns of `system.tables`.

**Comparison: the dev database.**

- The desired state is always loaded into an **empty scratch ClickHouse** and inspected back.
  The comparison is between the target and the *server-normalised* desired state, never raw
  text: "ClickHouse rewrites expressions when it stores them: defaults, TTLs, sort keys,
  partition keys, and view queries. Atlas compares them after loading the desired state on
  the dev database".
- Expression defaults: "a default that names another column is planned as changed when its
  text differs" (the earlier evaluation of `SELECT <from> = <to>` was removed from the skill
  on 2026-11-05).
- Since 2026-06-08 the changes of one table go into one `ALTER` (all or nothing), with
  `alter_sync=2` once at its end in cluster mode
  ([changelog](https://atlasgo.io/changelog/clickhouse-merged-alter-statements)).
- The guard rails are explicit:
  - The dev server must run the target's **major version**, or the command fails.
  - Settings the schema relies on must be passed on both URLs.
  - Cluster targets need a clustered dev database.
  - `has_user_defined_zookeeper_path` must match on both URLs.
  - A view's `security` drifts if `default_normal_view_sql_security` differs between dev and
    target.
- Inspection reads structured metadata (columns, keys, engines, settings, projections from
  24.10), not one hash of `SHOW CREATE`.

**Cluster.**

- `mode=cluster` adds ``ON CLUSTER `{cluster}` `` (the macro), `SYNC` on drops, and
  `alter_sync=2`. Exceptions: `Replicated` databases, the replicated user storage, and UDFs
  when `user_defined_zookeeper_path` is set.
- On connect it reads `system.settings` and `system.macros`, and fails if it is not allowed to.
- On Cloud, `MergeTree`/`Replicated*` and their `Shared*` forms compare as equal.
- Engines are never rewritten: the user writes `ReplicatedMergeTree` / `Distributed('{cluster}', …)`.

**Env values / secrets.**

- Values come from HCL input variables.
- Secret *settings* (named collection values, `kafka_sasl_password` and similar) are never
  written unless `sensitive = ALLOW`; masked `[HIDDEN]` values are compared as equal.
  Credentials inside engine arguments or dictionary sources **are written** into migration
  files: `-- atlas:sensitive` keeps them out of logs only, and the skill advises named
  collections (corrected 2026-11-13; the refusal to recreate an object holding a secret was
  removed from the skill on 2026-11-05).

**Kinds.** The widest in the survey: databases, tables, views, MVs (including refreshable with
`DEPENDS ON`), dictionaries, lambda and WASM UDFs, WASM modules, named collections, users,
roles, grants, row policies, settings profiles. Not managed: the `Dictionary` engine,
`WindowView`, `LiveView` (read as plain views). Some kinds are opt-in through `mode` flags.

---

## 5. chkit (obsessiondb, TypeScript)

**Ordering [src].**

- [`packages/core/src/object-dependencies.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/core/src/object-dependencies.ts)
  builds a graph with a **token-level scanner**, not a full parser. It collects:
  - qualified `db.name` pairs;
  - the first argument of `dictGet*`, `dictHas`, `dictIsIn`, `joinGet*` and `dictionary()`;
  - unqualified `FROM`/`JOIN` targets, with CTE scoping tracked so that CTE names are not
    mistaken for tables;
  - the MV `to`, the RMV `refresh.dependsOn`, `dictGet` in column defaults, and the
    `CLICKHOUSE` dictionary source (`TABLE`/`DB` or `QUERY`, scanned recursively).
- `orderByDependencies` is a **stable topological sort**: input order is kept wherever the
  graph allows. Cycles are found as SCCs and kept together.
- In [`planner.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/core/src/planner.ts),
  operations are first sorted by rank: drops, alters, `create_database`, `create_table`,
  `create_view`, others. The drop and create segments are then reordered by the graph,
  inverted for drops.

**Comparison [src].**

- Plans diff the TS definitions against a stored snapshot.
- `drift` compares against the live server.
  [`packages/clickhouse/src/canonicalize.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/clickhouse/src/canonicalize.ts)
  sends every expression fragment (defaults, TTL, keys, index expressions, view queries) to the
  server in one batch, `SELECT arrayMap(f -> formatQuerySingleLineOrNull('SELECT ' || f), [...])`,
  and compares the server-formatted forms. It falls back to its own string normaliser on NULL.
  The comment explains why: "The server rewrites expressions on the way in … which no local
  string normalizer can reproduce".
- It compares field by field: `system.columns`, `system.data_skipping_indices`, engine clauses.
  It never hashes whole `SHOW CREATE` text.
- Engines are normalised by stripping a leading `Shared`
  ([`sql-normalizer.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/core/src/sql-normalizer.ts)).

**Cluster [src].**

- [`on-cluster.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/core/src/on-cluster.ts)
  injects `ON CLUSTER` after known statement anchors. It also keeps a list of anchors chkit
  does not emit yet, as a forward-compatible safety net.
- [`ddl-propagation.ts`](https://github.com/obsessiondb/chkit/blob/HEAD/packages/clickhouse/src/ddl-propagation.ts)
  waits until **every replica** shows the expected `system.columns` values before the next
  statement runs ("an ALTER that runs on a replica that has not applied the previous one can
  write back its stale schema").

**Env values.** The config is TypeScript (`process.env.CLICKHOUSE_URL ?? …`), so the schema is
code and values are computed rather than substituted [src: `clickhouse.config.ts`].

**Kinds.** Tables, views, MVs (including refresh), dictionaries [src: `model.ts`]. No functions,
named collections or RBAC in the core model [inf: not found in `core/src`].

---

## 6. housekeeper (Noibu, Go)

**Ordering [src].**

- [`pkg/schema/generator.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/schema/generator.go)
  emits diffs in a **fixed kind order**: roles, functions, databases, tables, dictionaries,
  views. Inside each kind it goes CREATE → ALTER → RENAME → DROP.
- Names inside a kind are `sort.Strings` ordered
  ([`pkg/schema/view.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/schema/view.go)).
- Views and MVs share one bucket, so a view over an MV, or an MV over a view, is ordered
  alphabetically. **This is modhouse's current problem.**
- The source files are concatenated through `-- housekeeper:import` directives
  ([`compile.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/schema/compile.go)), so
  file order is user-declared.

**Comparison [src].**

- `diff` starts a Docker ClickHouse of the configured version, **applies the existing
  migrations**, and reads the result back from `system.tables.create_table_query` and similar
  ([`pkg/cmd/diff.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/cmd/diff.go),
  [`pkg/clickhouse/views.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/clickhouse/views.go)).
- Both that output and the desired files are parsed with its **own participle grammar**
  ([`pkg/parser`](https://github.com/Noibu/housekeeper/tree/HEAD/pkg/parser)) and compared as
  ASTs.
- The desired state itself is **not** replayed on the server. Server rewrites
  (e.g. `INTERVAL` → `toInterval*`) must therefore be covered by the grammar and comparison
  code [inf].
- Normalisation is local, e.g. stripping backticks (`normalizeIdentifier`).

**Cluster [src].** A configured cluster is injected as `ON CLUSTER` into every dumped statement
except housekeeper's own tracking database
([`dump_schema.go`](https://github.com/Noibu/housekeeper/blob/HEAD/pkg/clickhouse/dump_schema.go)).

**Env values.** No substitution mechanism found [inf: only `text/template` for project
bootstrapping].

**Kinds [src].** Databases, tables, views, MVs, dictionaries, functions, named collections,
roles, grants. No `REFRESH` in the view grammar, so no RMVs.

---

## 7. clickhouse-migrations (zifter, Python)

Not on the original list, but the closest in spirit to modhouse's `dump` and `refresh`.

**Ordering of a dump [src].**
[`schema_dump.py`](https://github.com/zifter/clickhouse-migrations/blob/HEAD/src/clickhouse_migrations/schema_dump.py)
merges two sources into one graph, then runs a heap-based Kahn sort (ties broken by name) and
reports cycles as errors:

1. `server_dependencies()` reads `dependencies_*` (source table → MV) and `loading_dependencies_*`
   from `system.tables`. The docstring notes both are "absent on old servers".
2. Every statement is **tokenised** (strings, quoted identifiers and comments recognised) to
   collect references to known objects, including the dictionary `CLICKHOUSE` source.

**Normalisation of a dump [src].** All token-based, "never a blind text replace":

- `UUID '…'` is removed.
- The own database qualifier is removed only on references to known objects.
- `Replicated*MergeTree('<path>','<replica>', …)` loses its first two arguments, so the server
  fills in `default_replica_path` / `default_replica_name` and the dump stays portable.
- The `Distributed`/`Merge`/`Buffer` database argument becomes `currentDatabase()`.
- The local `DB '<db>'` is dropped from a dictionary source.

**Comparison: scratch database [src].**
[`schema_diff.py`](https://github.com/zifter/clickhouse-migrations/blob/HEAD/src/clickhouse_migrations/schema_diff.py):

- It "never parses ClickHouse DDL itself beyond the statement header". The target file is
  replayed into a throwaway database, with `ON CLUSTER` removed and `Replicated*` made local.
- `system.tables`, `system.columns`, `system.data_skipping_indices` and `SHOW CREATE` of both
  databases are compared.
- Known limitation from the README: engines with side effects (Kafka, URL, remote dictionaries)
  are really instantiated in the scratch database.
- CI covers LTS releases from 23.3 to 26.8 [docs].

**Env values [src].**
[`substitution.py`](https://github.com/zifter/clickhouse-migrations/blob/HEAD/src/clickhouse_migrations/substitution.py):

- `${NAME}`; an unset variable fails; `$${NAME}` escapes.
- Errors never contain values.
- Checksums are taken from the **raw** file.
- No reverse substitution anywhere.

**Kinds.** Tables, views, MVs, dictionaries.

---

## 7a. clickhouse-migrations (VVVi, npm)

A different project under the same name (TypeScript, npm `clickhouse-migrations`). A plain
migrator; listed for two details modhouse lacks. All facts are from the README [docs].

- Numbered files (`1_init.sql`), applied in order; a `_migrations` table with checksums; an
  applied file may not change.
- The database is created unless `--skip-db-creation` (for users without `CREATE DATABASE`);
  `--db-engine` / `--table-engine` set `ON CLUSTER` and replicated engines for the database
  and the version table. No lock, no wait for the DDL queue.
- `${NAME}` substitution is opt-in (`CH_MIGRATIONS_SUBSTITUTE_ENV`), fails on an unset or
  malformed placeholder, `$${` escapes; the checksum is of the raw file.
- **`SET` in a file applies to the whole file:** assignment-style `SET name = value`
  statements are collected before the file runs, and the last assignment of each setting is
  sent with **every query of the file** (also the ones before the `SET`), per HTTP request,
  so it works behind a load balancer without session state. Settings do not carry over to
  the next file; `SET ROLE` and other session commands are not supported.
- A file with an unterminated quote / comment or a malformed `SET` fails before any of its
  queries run.

---

## 8. dbt-clickhouse

- **Ordering [docs, well known].**
  - The DAG comes from `ref()` / `source()` in Jinja: user-declared, but declared inline in
    the SQL, so it cannot drift from the query.
  - Objects outside dbt (Kafka engines, trigger MVs) are out of scope.
- **Live introspection [src].**
  - `clickhouse__list_relations_without_caching` in
    [`macros/adapters.sql`](https://github.com/ClickHouse/dbt-clickhouse/blob/HEAD/dbt/include/clickhouse/macros/adapters.sql)
    **regex-parses `create_table_query`** for the MV `TO` target.
  - It finds `REFRESH` / `APPEND` by position search in the text.
  - It reads `clusterAllReplicas(cluster, system.tables)` and counts distinct `_shard_num` to
    decide whether an object lives "on cluster".

  So even ClickHouse's own adapter text-parses.
- **Cluster [src].**
  - [`relation.py`](https://github.com/ClickHouse/dbt-clickhouse/blob/HEAD/dbt/adapters/clickhouse/relation.py)
    adds `ON CLUSTER` when `cluster` is set, unless the database engine contains `replicated`.
  - `database_engine: Shared` is handled for Cloud.
  - With cluster mode or a Replicated database it sets
    `database_replicated_enforce_synchronous_settings=1`
    ([`dbclient.py`](https://github.com/ClickHouse/dbt-clickhouse/blob/HEAD/dbt/adapters/clickhouse/dbclient.py)).
- **Comparison.** None. Models are rebuilt or swapped (`EXCHANGE TABLES`), never diffed.
- **Env values.** Jinja `env_var()`, `var()`, `target` [docs].
- **Kinds.** Materialisations `table`, `view`, `materialized_view`, `dictionary`,
  `distributed_table`, `incremental`, `s3`, `snapshot`, `seed` [src: `macros/materializations/`].

---

## 9. SQLMesh (sqlglot)

- **Ordering [src].** `full_depends_on` in
  [`sqlmesh/core/model/definition.py`](https://github.com/TobikoData/sqlmesh/blob/HEAD/sqlmesh/core/model/definition.py)
  is the explicit `depends_on` united with `find_tables(render_query())`: parsed with sqlglot in
  the model's dialect. It can be turned off (`extract_dependencies_from_query`).
- **Comparison [src].** `data_hash` hashes the rendered model (query, kind, statements,
  properties) and compares it with the fingerprint stored in SQLMesh's own state, not the live
  database. Version drift of ClickHouse does not matter because the server's text is never
  read back.
- **Cluster [src].**
  [`engine_adapter/clickhouse.py`](https://github.com/TobikoData/sqlmesh/blob/HEAD/sqlmesh/core/engine_adapter/clickhouse.py)
  has run modes `CLOUD` (`cloud_mode`) and `CLUSTER` (`cluster` set). `ON CLUSTER` is added
  except inside a `Replicated` database ("ON CLUSTER is not allowed for Replicated database").
  `EXCHANGE`/`RENAME` assert that both sides have the same cluster scope. On Cloud, CTAS is
  split into two steps.
- **sqlglot ClickHouse dialect [src, partial].**
  [`sqlglot/parsers/clickhouse.py`](https://github.com/tobymao/sqlglot/blob/HEAD/sqlglot/parsers/clickhouse.py)
  parses `ON CLUSTER` and `REFRESH … DEPENDS ON`. I found no `CREATE DICTIONARY` grammar.
  [inf] Dictionaries probably fall back to an opaque `Command`, so sqlglot is not a complete
  ClickHouse DDL parser.
- **Kinds.** Models: tables and views. No dictionaries, Kafka or RBAC.

---

## 10. PostHog

[src via raw GitHub fetch]:

- **`run_sql_with_exceptions`** in
  [`posthog/clickhouse/client/migration_tools.py`](https://github.com/PostHog/posthog/blob/HEAD/posthog/clickhouse/client/migration_tools.py)
  **never adds `ON CLUSTER`**. It sends the SQL to hosts chosen by `node_roles`:
  - `sharded=True` → one host per shard;
  - `is_alter_on_replicated_table=True` → any one host, so replication propagates it;
  - otherwise every host with the role.

  Locally everything collapses to all nodes.
- **Engines** are rendered by Python classes
  ([`table_engines.py`](https://github.com/PostHog/posthog/blob/HEAD/posthog/clickhouse/table_engines.py)):
  - `ReplicatedMergeTree('/clickhouse/tables/{shard_key}/posthog.<table>', '{replica_key}')`
    with server macros left in place;
  - "REPLICATED" mode uses `noshard` + `{replica}-{shard}`;
  - tests get unique ZK paths "because ZK is not automatically cleaned up after DROP TABLE".
- **Kafka** tables use a **named collection** by default
  ([`kafka_engine.py`](https://github.com/PostHog/posthog/blob/HEAD/posthog/clickhouse/kafka_engine.py)).
  The broker list lives in server config, not in DDL, and the collection name comes from
  settings.
- **Ordering**: numbered migrations, hand-ordered.
- **Comparison**: none against a live DB that I found.
- PostHog/chschema (HCL) is covered in ALTERNATIVES.md.

---

## 11. SigNoz schema migrator

[src]
[`cmd/signozschemamigrator`](https://github.com/SigNoz/signoz-otel-collector/tree/HEAD/cmd/signozschemamigrator):

- Migrations are Go values implementing `Operation`, with `ToSQL`, `IsMutation`, `IsIdempotent`,
  `IsLightweight`, `OnCluster(name)`, `WithReplication()` and `ShouldWaitForDistributionQueue`.
- `WithReplication` swaps `MergeTree` → `ReplicatedMergeTree` in the engine struct.
- Sync operations block the upgrade. Mutations and heavy operations run asynchronously.
- The manager waits for `system.distributed_ddl_queue`, for `system.mutations` on every host,
  and for `system.distribution_queue` before materialisation changes.
- Order is a hand-written list. No comparison.

The README explains why golang-migrate was abandoned: no cluster mode, mutation timeouts
leaving a "dirty" database, and parallel-runner races.

---

## 12. Plain migrators

- **goose [src].**
  - The ClickHouse dialect
    ([`internal/dialects/clickhouse.go`](https://github.com/pressly/goose/blob/HEAD/internal/dialects/clickhouse.go))
    creates a plain `MergeTree` version table with no cluster support, and deletes with
    `ALTER … DELETE SETTINGS mutations_sync = 2`.
  - `-- +goose ENVSUB ON` does env substitution
    ([`internal/sqlparser/parser.go`](https://github.com/pressly/goose/blob/HEAD/internal/sqlparser/parser.go)).
- **golang-migrate [src].** `x-cluster-name` creates the version table `ON CLUSTER`;
  `x-migrations-table-engine` is configurable
  ([`database/clickhouse/clickhouse.go`](https://github.com/golang-migrate/migrate/blob/HEAD/database/clickhouse/clickhouse.go)).
- **houseplant [src].**
  - YAML migrations with **per-environment sections** (`development:` / `production:` keys
    picked by `HOUSEPLANT_ENV`) and `{table}` / `{table_definition}` format placeholders.
  - `CLICKHOUSE_CLUSTER` → `ON CLUSTER` + `ReplicatedMergeTree` for the version table.
  - `schema.sql` is written in a **fixed kind order**: MergeTree tables, MVs, dictionaries,
    alphabetical within each
    ([`houseplant.py`](https://github.com/juneHQ/houseplant/blob/HEAD/src/houseplant/houseplant.py)).
- **Liquibase ClickHouse extensions [docs].**
  - [mediarithmics/liquibase-clickhouse](https://github.com/mediarithmics/liquibase-clickhouse):
    a cluster config makes the changelog tables `ReplicatedMergeTree`; user changesets must
    carry `ON CLUSTER` themselves. Known lock bug: `ALTER … ON CLUSTER` returns no row count
    ([issue #23](https://github.com/MEDIARITHMICS/liquibase-clickhouse/issues/23)).
  - The genestack fork moved the state to `KeeperMap`.
  - None of them handle ordering or comparison.
- **Bytebase [docs].** ClickHouse supports the change workflow only. "Schema management is only
  applicable to RDBMS", and ClickHouse is not in the schema-sync object table
  ([supported databases](https://docs.bytebase.com/introduction/supported-databases),
  [schema sync](https://docs.bytebase.com/change-database/synchronize-schema)).

---

## 13. Postgres contrast: who uses `pg_depend`

- **migra / schemainspect [src].**
  [`deps.sql`](https://github.com/djrobstep/schemainspect/blob/HEAD/schemainspect/pg/sql/deps.sql)
  joins `pg_depend` with `pg_rewrite` (`_RETURN` rules) to get view → table/view/function edges
  from the catalog. `migra/changes.py` uses `dependents` when `dependency_ordering` is on. The
  server's own dependency catalog is the source of truth.
- **pgschema [src].**
  - `pg_depend` is used to filter extension members and for function → function edges
    (`GetFunctionDependencies` in `ir/queries/queries.sql`).
  - **View ordering is identifier matching** in the view definition (`viewDependsOnView` →
    `containsIdentifier`, in `internal/diff/view.go`), with Kahn's algorithm and deterministic
    cycle breaking. So even with `pg_depend` available, part of the graph is text-derived.
  - The desired state is applied to an **embedded or external Postgres in a temporary schema**
    (`internal/postgres/desired_state.go`), i.e. a dev database.
- **sqldef [src].** Its own parser for both sides; `SortTablesByDependencies` in
  `schema/ddl_ordering.go` buckets by kind and orders views by parsed references. No ClickHouse
  support.

The contrast: Postgres records every dependency in a catalog at CREATE time. ClickHouse records
the full graph too, but **keeps it internal**. Only the MV-source and loading subsets reach
`system.tables`.

---

## 14. Update 2026-11-13: the rest of ClickHouse's list, and what changed

Clones in `/tmp/migrators` (read only, nothing of them run); commits in Sources. Tags as
above.

**chkit since `2f9c708` (144 commits, beta.13–16).**

- **Lock (#716) [src]** `packages/cli/src/commands/migrate/lock.ts`. A claim row in the
  journal (`ReplacingMergeTree`): a run writes its claim, reads all claims back through
  `clusterAllReplicas` (or with `insert_quorum='auto'` / `select_sequential_consistency=1`
  on one endpoint) and holds the lock when no other unreleased claim exists.
  - Heartbeat 10 s, validity 60 s, lease 120 s. A stale-looking claim is watched for
    validity + 5 s on the run's own clock before a takeover.
  - **Every request first checks that the last confirmed renewal is younger than the
    validity (`assertHeld`)**; this covers a process paused between heartbeats.
  - `--break-lock <claim>`. After acquiring, the run re-reads the journal and stops when
    it changed unexpectedly (`journal_changed`).
- **Outcome of a killed statement (#672, #701) [src]** `migrate/async-apply.ts`.
  - A `mode=async` statement's first attempt gets a deterministic `query_id`
    (sha256 of database, journal, file, index); retries get random ones, journaled
    before they are sent.
  - A re-run attaches to a running attempt found in `system.processes` of every replica,
    or reads its outcome from `system.query_log` (retried 10 s for the flush interval).
    It resubmits only after a real failure, running `-- before-retry:` SQL first.
  - Missed by the first survey, present at `2f9c708` already: `mode=async`,
    `mode=barrier` (waits for the inserts running when the step starts), and
    `generate --cutover`. The cutover rebuilds a table without pausing writers:
    1. mirror MV into a shadow table;
    2. barrier;
    3. `ATTACH PARTITION ALL FROM` into a snapshot;
    4. keyed copy;
    5. count + hash verification;
    6. `EXCHANGE`;
    7. reconcile.

    It refuses merging engines, TTL and tables fed by background writers, including
    `ObjectStorageQueue` (`core/src/cutover.ts:115-126`).
  - Facts from its docs: an async insert sent with `wait_for_async_insert=0` loses its
    buffered rows when its table is exchanged; an insert at the instant of the swap can
    fail with 741 `TABLE_UUID_MISMATCH`.
- **Statement fingerprints (#599) [docs].** A hash of each journaled statement without
  comments and whitespace; a resume refuses a completed statement that changed.
- **Server-default guard (#466) [src].** `migrate` refuses when the server's MergeTree
  `index_granularity` default differs from the configured one. Dictionary `LIFETIME(300)`
  is compared as `MIN 0 MAX 300`.
- **Lint (#665) [src].** A replace-mode RMV (no `APPEND`) into a `Replicated*` target is a
  warning: refused by the server in an Atomic database, which chkit cannot see offline.
- Ordering (`object-dependencies.ts`) unchanged: references only, no data-flow classes.

**Atlas [docs].** Corrections are made in section 4.
- `allow_recreate` now states its scope: a Keeper path built from `{database}`/`{table}`
  is recreated with data loss; `{uuid}` or a server-default path is rebuilt into a copy.
- A cluster dev database must be a separate cluster that mirrors the topology.
- `atlas security scan` compares the server version with a CVE list.

**housekeeper [src]** (same commit; items the first survey missed).
- Heuristic rename detection (`pkg/schema/rename.go:29`): equal properties apart from the
  name produce `RENAME`. For the source of an MV that is the silent disconnection rule
  `rename_of_view_source` refuses (26.x).
- Column changes propagate to `CREATE TABLE … AS src` tables (`pkg/schema/table.go:217`).
- Snapshot files consolidate applied migrations.

**PostHog/chschema [src]** (HCL, `hclexp`; not on ClickHouse's list). Declarative and
diff-only: no apply, state or lock.
- **Comparison.** Its fork of `clickhouse-sql-parser` parses both sides and reprints
  queries; an unparseable query is kept raw "may diff as drift".
- **Ordering.** Kahn's sort over its edges inside fixed phases.
- **Cluster.** Per-node dumps grouped by `system.macros`; the literal UUID in Keeper paths
  is masked as `{uuid}`.
- **Planning.**
  - Unsafe (`unsafeReasons`, `sqlgen.go:1311`): engine, keys and column reorder.
  - An MV query change becomes `MODIFY QUERY` only when the new columns are an
    order-preserving superset accepted by the destination with identical types
    (`diff.go:778-836`).
  - `ADD INDEX` / `ADD PROJECTION` come with a `MATERIALIZE` marked manual: printed
    commented out, skipped by executors.
- **Secrets.** A statement containing `[HIDDEN]` is never emitted.
- **Tests.** One version (26.8); a round-trip test from a production `dump-sql` must give
  byte-identical `SHOW CREATE`.

**Ptah [src]** (Go, multi-database "Atlas alternative").
- **Support for ClickHouse is limited.** No dictionaries, Distributed, Kafka, Replicated
  engines or `ON CLUSTER`. MVs are inner-engine only.
- **Comparison.** A shadow database. The server canonicalises row-policy filters only;
  RMV schedules are respelled in code.
- **Planning.**
  - An MV query change is drop + create (no `MODIFY QUERY`: no column list to prove it).
  - Readonly-after-create MergeTree settings are refused (`chsql/settings.go:30-43`).
  - `MODIFY ORDER BY` only for a trailing drop or new columns.
- **Safety.**
  - No lock on ClickHouse.
  - A dirty revision row records statement progress and the error.
  - `--expect-sequence` refuses when the selection made under the lock differs from the
    approved one.
  - Objects whose read was incomplete are "undecided" and fail drift.
  - Replay into the shadow database passes a confinement guard (`clickhousereplay/guard.go`):
    `ON CLUSTER`, `SYSTEM`, global DDL, cross-database writes and engines outside an
    allowlist are refused, failing closed.
- **Tests.** A capability matrix as data: probe plans per release line (24.10 … 26.10)
  assert the preset's claims against the server.

**Plain runners [src]** (sections 7, 7a, 12).
- **zifter's Keeper lock** is opt-in.
  - It takes over a stale lock by a non-strict `DELETE` and a new insert: the race of
    modhouse's `TestStaleLockRace`.
  - Its heartbeat keeps the migration running when the lock is lost ("a half-applied
    migration is worse than a loud log line").
  - Its logs show the raw text with placeholders, never substituted values
    (`migrator.py:401-433`).
  - `validate` adds `destructive`, `standalone-set` and `on-cluster-mismatch` checks and
    ships as a pre-commit hook.
  - CI runs 9 releases (23.3 … 26.9) against 4 nodes with ZooKeeper.
- **Recording failures.** golang-migrate keeps a `dirty` bit and nothing else. goose,
  VVVi, houseplant and zifter record nothing for a failed migration.
- **houseplant** splits files with a bare `split(";")`.

**General-purpose tools [src].**
- **Flyway** (community plugin, ~600 LOC):
  - `ON CLUSTER` on its own DDL only; history `ReplicatedMergeTree` under
    `/clickhouse/tables/{shard}/…`, so one history per shard;
  - no lock ("ClickHouse does not support locking");
  - a failure leaves `success=0` until `repair`;
  - SQL callbacks (`beforeMigrate.sql`, `afterMigrateError.sql`).
- **Liquibase** (MEDIARITHMICS, inactive since 2023):
  - its lock is `ALTER UPDATE LOCKED=1 WHERE LOCKED=0` (mutations, no real CAS);
  - its timestamp function is a literal frozen at class load;
  - `modifyDataType` is a silent no-op;
  - preconditions with `MARK_RAN`.
- **Sqitch** (core, 25.8+):
  - a registry on MergeTree with lightweight updates; no lock, no cluster;
  - a verify script per change;
  - on a failed verify it runs the revert script as a compensating action, the only
    recovery it has on ClickHouse.
- **Alembic** (clickhouse-sqlalchemy):
  - autogenerate compares only the columns of an MV's target, never its `SELECT`;
  - it changes the target by DETACH → ALTER `.inner` → ATTACH;
  - version updates are asynchronous mutations.
- **Bytebase**:
  - no state on ClickHouse;
  - "transaction" mode logs a `ROLLBACK` that ClickHouse cannot do;
  - sync classifies MVs and dictionaries as tables, and dump is in `system.tables` order;
  - no ClickHouse SQL-review rules.

**Where modhouse stands.**
- **Plain runners and general-purpose tools.** They put `ON CLUSTER` on their own table
  only. They have no lock or an unsound one, and no object order.
- **zifter** is the closest in spirit (scratch-database diff, KeeperMap lock, offline
  validation, a wide version matrix). Its lock is unsound in the takeover and when lost.
- **Declarative tools** (Atlas, chkit, housekeeper, chschema, Ptah) generate migrations from
  a desired state. modhouse goes the other way: human migrations, proven equal to the
  schema files.
- **Only in modhouse:**
  - the consistency proof;
  - order by data flow (trigger / initiator);
  - probes on a live server (first refresh, dictionary load, data flow);
  - modules with ownership;
  - a corpus of real schemas.
- **Missing in modhouse:**
  - generation from a diff (by design);
  - the outcome of a killed long statement;
  - a destructive-change guard (v0.2).

**Taken (2026-11-13).**
1. **Values of variables in logs and errors** (zifter). The debug log of statements, the
   server errors (which repeat the statement) and the `failed` events wrote substituted
   values. Now the statements are logged from the source, as zifter does, and every
   occurrence of a value in the server's text is replaced by its placeholder
   (`sqlfile.Redactor`).
2. **A lock checked before every statement** (chkit `assertHeld`): `state.CheckLock`.
3. **Rule `materialize_after_add`** (chschema's manual `MATERIALIZE`), the SQL of a dry run
   printed from the source, and the playbook entry "Keep secrets out of SQL" on named
   collections (Atlas gives the same advice; 2026-11-14).

The rest is in ROADMAP v0.2 ("From the tools survey of 2026-11-13").

---

## Feature comparison: modhouse and the two clickhouse-migrations

★ marks a feature essential to modhouse (its reason to exist). ✓ present · ~ partial or
assembled by hand · ✗ absent. zifter and VVVi columns from their READMEs; zifter's dump,
diff and substitution also checked in source. State of 2026-11-05.

| Feature | ★ | modhouse | zifter (Python) | VVVi (npm) |
|---|---|---|---|---|
| Modules: `depends_on`, prefixes, ownership | ★ | ✓ | ✗ one flat folder | ✗ |
| Versioned migrations, journal, re-run after failure | ★ | ✓ event journal | ✓ `schema_versions`, md5; a failed migration stays `pending` | ✓ `_migrations`, checksum |
| Fresh install from a snapshot | ★ | ✓ | ~ `dump` produces ordered SQL; applying it and `baseline --to V` are manual | ✗ |
| Snapshot and migrations proven consistent | ★ | ✓ `check consistency` | ~ assembled in CI: `migrate` into a scratch database, then `dump --check` | ✗ |
| Rebuild the snapshot with one command | ★ | ✓ `schema refresh` | ~ `dump --out` | ✗ |
| Adopt an existing database | ★ | ✓ compared with the lock + preconditions | ~ `baseline` marks migrations applied, compares nothing | ✗ |
| Cluster safety | ★ | ✓ wait for every host, DDL queue, Keeper lock by default | ~ replicated state table, `ON CLUSTER` written by the user, KeeperMap lock by flag, no wait for the DDL queue | ~ engine of the state table and the database |
| `${VAR}` | ★ | ✓ | ✓ by flag, checksum of the raw file | ✓ by flag |
| `validate` | ★ | ✓ 11 rules | ✓ 11 offline checks, pre-commit hook | ~ file syntax only |
| `verify` (presence, replicas) | ★ | ✓ | ✗ | ✗ |
| `plan`, `status`, `--dry-run` | ★ | ✓ | ✓ `status --format json`, `--dry-run` | ✗ |
| Tests: smoke, contracts, scenarios | ★ | ✓ | ✗ | ✗ |
| Layer tests | ★ | ✓ | ✗ | ✗ |
| Skip by tags | ★ | ✓ | ~ explicit `--migrations` list | ✗ |
| `rollback` / `reapply` | | ✓ | ✓ `.down.sql`, `--steps`, `--to` | ✗ |
| `dump` / `diff` | | ✓ | ✓ | ✗ |
| Drift, protection from destructive changes | | v0.2 | ✓ `dump --check`; destructive statements commented out in `diff` | ✗ |
| Migrations generated from a diff | | ✗ on purpose | ✓ `diff --to schema.sql` writes a migration for review | ✗ |
| `SET` in a file | | ~ untested (statements sent one by one) | ? | ✓ applies to the whole file |
| Version matrix in CI | | 25.3 / 25.8 / latest | every LTS from 23.3 to 26.8, a 4-node cluster | ? |

Conclusions:

- **zifter is the closest tool to modhouse:** migrations, a text snapshot and a dump ordered by
  the graph. For a one-module project "`dump` + `baseline` + `dump --check` in CI" gives about
  two thirds of modhouse. Missing: modules and ownership, tests, `verify`, comparison on adopt,
  waiting for DDL on every host.
- **Worth taking:** CI over every supported LTS (H9); destructive statements commented out
  until an explicit flag (v0.2, with drift); VVVi's `SET` semantics — the last assignment
  applies to every query of the file (H1).

---

## Cross-cutting observations

1. **Nobody hashes whole `SHOW CREATE` text across versions.** Every desired-vs-actual tool does
   one of:
   - (a) replay the desired state on a scratch server of the same version and compare there:
     Atlas, clickhouse-migrations, pgschema; housekeeper replays only migrations;
   - (b) compare structured fields from `system.columns` / `system.tables` /
     `system.data_skipping_indices`, with expressions canonicalised by the server: Atlas, chkit;
   - (c) never read the server back and compare with stored own state: SQLMesh, dbt.

   Atlas requires the same **major version**, and the same settings, on both sides.
2. **Dependency discovery is always partly text-based in ClickHouse land**, because the server
   does not expose the referential graph. The best tools combine:
   - the server's structured columns where they exist (`loading_dependencies_*`,
     `dependencies_*`: Atlas on 24.1+, clickhouse-migrations);
   - a **token-level** scanner that respects strings, quoted identifiers, comments and CTE
     scope (chkit, clickhouse-migrations).

   Nobody regex-parses `EXPLAIN QUERY TREE`.
3. **Retry until convergence** is the robust fallback for *creation* when order is unknown
   (clickhouse-backup, clickhouse-operator). It works because ClickHouse fails a CREATE
   immediately when a referenced object is missing for views and MVs. It does not help for
   objects that are created lazily: dictionaries, `Distributed`, `Buffer`, `Merge` and Kafka
   create fine without their targets [inf from server behaviour; not re-tested here].
4. **Cluster handling converges on the same rules everywhere:**
   - use the `{cluster}` macro or a configured name;
   - no `ON CLUSTER` inside `Replicated` databases (dbt, SQLMesh, Atlas, clickhouse-backup);
   - treat `Shared*` as equal to OSS engines on Cloud (Atlas, chkit, clickhouse-migrations);
   - wait on replicas (`alter_sync=2`, `SYNC`, polling `system.columns`, DDL queue).
5. **Env values.** No tool reverse-substitutes values into placeholders when dumping.
   - Atlas never writes secrets and treats `[HIDDEN]` as equal.
   - PostHog moves brokers and credentials into **named collections**, so DDL carries only a
     name.
   - clickhouse-migrations hashes the raw, unsubstituted file.
   - Portable Replicated paths come from **omitting** the engine arguments and relying on the
     server's `default_replica_path` / macros (clickhouse-migrations, Atlas guidance).

---

## Lessons for modhouse

### (a) Correct object order once, without manual `depends_on`

1. **Order from a graph, not from file names.** Keep phases as coarse buckets if desired. Inside
   a phase, and ideally across phases, build an object graph and use a stable topological sort:
   chkit's `orderByDependencies` keeps alphabetical order as the tie-breaker and groups cycle
   members together. This removes the alphabetical-order guess.
2. **Build edges with a token scanner, not regexes over `EXPLAIN QUERY TREE`.** The useful edge
   set is the one the server's own `DDLDependencyVisitor` collects:
   - MV `TO`;
   - `FROM`/`JOIN` tables of views and MVs, including subqueries, with CTE names excluded;
   - `dictGet*` / `dictHas` / `dictIsIn` / `joinGet` first arguments anywhere (column defaults,
     TTL);
   - `Dictionary(…)`, `Buffer(…)`, `Distributed(…)`, `Merge(…)` engine arguments;
   - dictionary `SOURCE(CLICKHOUSE(TABLE/DB/QUERY))`;
   - RMV `DEPENDS ON`;
   - `AS other_table`.

   chkit (~370 lines TS) and clickhouse-migrations (Python) show this is tractable without a
   full grammar. Treat unknown references as "external" rather than errors.
3. **Cross-check against the server after a scratch install.** modhouse already installs into a
   scratch DB (`InstallScratch`). After the install, read `system.tables`
   (`dependencies_*`, `loading_dependencies_*`) and assert that every edge the server reports is
   honoured by the computed order. Disagreement is a bug report, not a silent reorder. This uses
   the server's truth where it exists (24.1+) without depending on it.
4. **Persist the derived order once (optional).** Atlas's `inspect | split` writes
   `atlas:import` lines generated from the graph. modhouse could record the computed order or
   edges in `schema.lock` (e.g. `after: [...]` per object), so that review shows order changes
   and install does not need to recompute them on every run. That is "derive once", not
   "declare manually".
5. **Retry as a safety net only.** A bounded retry-in-passes for CREATE (clickhouse-backup,
   operator) can rescue an incomplete graph, but it should warn loudly. Lazily created objects
   (dictionaries, Distributed, Kafka) succeed out of order, so retry cannot validate their
   order.

### (b) Version- and setting-independent schema comparison

1. **Stop hashing raw `SHOW CREATE` as the only identity.** Hash a canonical form instead.
   Options, from weakest to strongest:
   - Pin output settings on the session used for dumping and hashing:
     `show_create_query_identifier_quoting_rule`, `…_quoting_style` (24.9+),
     `format_display_secrets_in_show_and_select=0`, `show_table_uuid_in_table_create_query_if_not_nil=0`.
     Record the server version in `schema.lock`, and treat a version change as "re-lock
     required", not "drift".
   - Re-canonicalise text through the server: `formatQuerySingleLine(…)` /
     `formatQuerySingleLineOrNull` (chkit). Both the repo file (after `${VAR}` substitution) and
     the live `SHOW CREATE` go through the same server, so formatting differences between
     versions cancel out. It does not cancel semantic rewrites that happen at CREATE time
     (implicit defaults, `INTERVAL` → `toInterval*`, added `SETTINGS index_granularity`).
   - **Scratch replay (Atlas, clickhouse-migrations):** apply the desired files to a scratch
     database *on the same server or version* and compare the scratch `SHOW CREATE` (or
     structured fields) with the target. Both sides then carry the same server rewrites. modhouse
     already has scratch install; reusing it for `verify` and `adopt` instead of a
     lock-file-only hash is the main technique to adopt. The lock can stay as an offline cache,
     keyed by server major version.
2. **Compare fields, not one blob, where precision matters.** `system.columns`
   (type, default_kind, default_expression, codec, comment), `system.tables`
   (sorting_key, partition_key, primary_key, sampling_key, engine, `engine_full` settings),
   `system.data_skipping_indices`, `system.projections`. Atlas and chkit do this. It also gives
   better drift messages than "hash differs".
3. **Normalise structurally with tokens, never with regexes.** Database prefixes, UUIDs and
   Replicated path arguments should be removed by a tokenizer that skips strings and comments,
   and only for references to *known* objects (clickhouse-migrations `normalize_statement`).
   This replaces the current regex stripping of database prefixes.
4. **Encode Cloud and engine-family equivalences explicitly:** `Shared*` = OSS, and
   `Replicated*` without arguments = with default paths. Write them as data, not scattered
   special cases.

### (c) Avoid hard-coded lists

1. **Object kinds.** Derive the kind from the server where possible: `system.tables.engine`
   (`View`, `MaterializedView`, `Dictionary`, everything else is a table), the presence of
   `REFRESH` in the statement header, `system.functions.origin = 'SQLUserDefined'`,
   `system.named_collections`, `system.row_policies`, `system.roles`, `system.users`. Keep an
   "unknown kind" path that is dumped and verified as opaque text instead of rejected (Atlas
   reads unmanaged views as plain views).
2. **"External" engines.** Do not keep a closed list of Kafka/RabbitMQ/… in code. Options:
   - Classify by **behaviour, read from the server**: `system.table_engines` has
     `supports_replication`, `supports_ttl`, `supports_sort_order`, `supports_parallel_insert`
     and so on [docs; check the columns per version]. "Not MergeTree-family and not
     View/MV/Dictionary" is a reasonable data-driven default for "external".
   - Or let the project config declare the list (phase tags already exist), with a built-in
     default that is configuration, not code.
3. **Env values: drop reverse substitution.** No surveyed tool reverse-maps values to
   placeholders. Safer alternatives:
   - In `schema refresh`, keep placeholders from the *existing* repo file when the substituted
     repo text equals the live canonical text. Otherwise write the live text and flag the lines
     that need a placeholder, instead of guessing which value belongs to which variable.
   - Hash the raw (unsubstituted) file in `schema.lock`, as clickhouse-migrations does, and
     compare live objects with the substituted rendering.
   - Push secrets out of DDL: use named collections for Kafka brokers and credentials (PostHog
     pattern) and macros for cluster, shard and replica. The server then expands them and the
     DDL is identical across environments, which removes most `${VAR}` uses. Atlas's rule "never
     write secrets; treat `[HIDDEN]` as equal" is worth copying for anything that remains.
4. **Cluster details from the server.** Read `system.macros` and `system.clusters` on connect
   (Atlas does), skip `ON CLUSTER` in `Replicated` databases (as everyone does), and prefer
   argument-less `Replicated*MergeTree` with the server's `default_replica_path` over
   environment-specific paths.

### Uncertainties

- Atlas internals are inferred from its docs. The exact dependency extraction code is not
  public.
- I did not run any tool. Behaviour claims about lazy creation (dictionaries, Distributed,
  Buffer, Kafka succeeding without their targets) come from general ClickHouse knowledge and
  should be checked on the target versions before relying on retry.
- `system.table_engines` capability columns differ between versions. Check them before using
  them for classification.
- How stable `formatQuery` output is across major versions is not documented. It removes
  whitespace and quoting differences, but modhouse should test it on the LTS versions it
  supports.

---

## Sources

Shallow clones taken 2026-11-04 (commit, date):

- ClickHouse/ClickHouse `6e1a5e4` (2026-11-04): `src/Backups/RestorerFromBackup.cpp`,
  `src/Backups/BackupMetadataFinder.cpp`, `src/Databases/DDLDependencyVisitor.{h,cpp}`,
  `src/Databases/DDLLoadingDependencyVisitor.{h,cpp}`, `src/Databases/TablesDependencyGraph.h`,
  `src/Databases/DatabaseReplicated.cpp`, `src/Storages/System/StorageSystemTables.cpp`,
  `src/Interpreters/DatabaseCatalog.h`
- ariga/atlas `06ecb07` (2026-11-03): `skills/atlas-clickhouse/**`; https://atlasgo.io/atlas-schema/sql,
  https://atlasgo.io/blog/2025/03/10/v032-atlas-ai-sql-imports, https://atlasgo.io/guides/clickhouse
- obsessiondb/chkit `2f9c708` (2026-11-04)
- Noibu/housekeeper `d9db9bd` (2026-02-19)
- zifter/clickhouse-migrations `6faf749` (2026-11-04)
- VVVi/clickhouse-migrations README at `1e3dc15` (2026-10-25), fetched 2026-11-05
- Altinity/clickhouse-backup `7982a44` (2026-11-02)
- Altinity/clickhouse-operator `a89fa9e` (2026-09-24)
- ClickHouse/dbt-clickhouse `664b05a` (2026-11-04)
- TobikoData/sqlmesh `c4dbac4` (2026-11-02); tobymao/sqlglot `bdaf7d1` (2026-11-04)
- SigNoz/signoz-otel-collector `6355ea5` (2026-11-03)
- pressly/goose `2d285d2` (2026-10-25); golang-migrate/migrate `504568a` (2026-09-09)
- juneHQ/houseplant `8511058` (2025-02-27)
- djrobstep/migra `3450382` (2025-08-25); schemainspect `deps.sql` (fetched);
  pgschema/pgschema `efce52b` (2026-11-01); sqldef/sqldef `e679c5c` (2026-10-30)
- PostHog/posthog (fetched raw files, master, 2026-11-04): `posthog/clickhouse/client/migration_tools.py`,
  `posthog/clickhouse/table_engines.py`, `posthog/clickhouse/kafka_engine.py`
- Bytebase: https://docs.bytebase.com/introduction/supported-databases,
  https://docs.bytebase.com/change-database/synchronize-schema
- Liquibase: https://github.com/mediarithmics/liquibase-clickhouse,
  https://github.com/MEDIARITHMICS/liquibase-clickhouse/issues/23,
  https://github.com/genestack/liquibase-clickhouse
- ClickHouse settings: https://clickhouse.com/docs/reference/settings/formats/show-create,
  https://github.com/ClickHouse/ClickHouse/pull/69448, https://github.com/clickhouse/clickhouse/issues/55239
- 2026-11-13 update (section 14): obsessiondb/chkit `8339422` (2026-11-13, delta from
  `2f9c708`); ariga/atlas `90dacfc` (2026-11-05, `skills/`); PostHog/chschema `7092826`
  (2026-10-29); stokaro/ptah `9ccc4b6` (2026-11-13); zifter/clickhouse-migrations `6faf749`;
  VVVi/clickhouse-migrations `1e3dc15` (source); flyway/flyway-community-db-support `c3df04a`
  (2026-10-22, `flyway-database-clickhouse`); MEDIARITHMICS/liquibase-clickhouse `fce65cb`
  (2023-07); sqitchers/sqitch `b08e5c8` (2026-09-26); xzkostyan/clickhouse-sqlalchemy
  `25721c3` (2025-11-25); bytebase/bytebase `487de53` (2026-11-13, `backend/plugin/db/clickhouse`)
