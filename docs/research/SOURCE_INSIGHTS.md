# What the ClickHouse source says: insights for modhouse

Status: research of 2026-11-08/09, reading only. The source is ClickHouse/ClickHouse
master at `6b96986` (2026-11-08), shallow clone without submodules. No server was run:
every item below is **not verified by a probe** unless it says otherwise; the probes
belong to the stage that uses the item ([ROADMAP.md](../ROADMAP.md), H10–H14). Items
marked *checked* were compared with modhouse's code or ClickHouse's source during the
research. Section A was probed and fixed in H10 (2026-11-09): the probes are in
[SERVER_FACTS.md](SERVER_FACTS.md), "Addendum (2026-11-09)", the outcome in the Status
column below and in [GUESSES.md](GUESSES.md) #50–55.

The question: what does the source of ClickHouse tell a migration tool about working with
the server — beyond [SERVER_FACTS.md](SERVER_FACTS.md), which probed behaviour from the
outside. The rule of the research: no reliance on internals that may change (classes,
private functions). The source is read to learn guarantees; every insight is expressed
through a surface a user sees — a statement, a setting, a system table, a SQL function,
`clickhouse-format` / `clickhouse-local`, documented behaviour, or behaviour pinned by a
stateless or integration test (a test is a contract signal). References are to the
source tree at that commit; versions come from `CHANGELOG.md`, `docs/changelogs/` and
the settings history.

Status of an item against SERVER_FACTS: **new**, **refines**, **contradicts**.

## A. Defects of modhouse found by the research

Each one is a part of stage H10.

| # | Defect | Evidence | Status |
|---|---|---|---|
| A1 | **The migration lock is not atomic.** Only the `INSERT` of the lock row sets `keeper_map_strict_mode = 1` (`internal/state/lock.go:132`); the stale-row delete, the heartbeat `UPDATE` and the release `DELETE` (`:164`, `:195`, `:217`) do not. Without strict mode KeeperMap scans the row, then writes or removes it with no version check (`src/Storages/StorageKeeperMap.cpp:268-331`, `:1773-1868`; engine docs `:2038-2066`). Races: B scans the stale row of C, A deletes it and inserts its own, B's delete removes A's row — two installs at once; a heartbeat of an owner that already lost the lock writes back over the new holder's row. A strict `DELETE` is fully atomic from 26.8 only (#112777): before it a missing node fell back to unversioned per-key removes | *checked* (modhouse code and the ClickHouse source) | fixed in H10 (probed: two holders without strict mode) |
| A2 | **`ALTER … ON CLUSTER` of a `Replicated*` table runs on one replica per shard**; the other replicas get it through replication. With the default `alter_sync = 1` the initiator waits for its own replica only, so "finished on all hosts" does not mean replica 2 has the column. Same for `OPTIMIZE`, `TRUNCATE`, mutations, index DDL; `DROP`, settings and comment ALTERs run on every host. `alter_sync = 2` waits for all replicas, `3` for the active ones (`replication_wait_for_inactive_replica_timeout`, 120 s). modhouse sets neither `alter_sync` nor `mutations_sync` | `src/Interpreters/DDLWorker.cpp:835-870` (*checked*), `src/Core/Settings.cpp:1217-1230` | fixed in H10 |
| A3 | **The lexer does not know `//` comments.** The server reads `//` as a comment to the end of the line (`src/Parsers/Lexer.cpp:344-353`, `docs/reference/syntax.mdx:65`); `sqlfile.commentLen` knows `--`, `# `, `#!`, `/* */`. `// don't; ok` opens a string at the apostrophe or splits at `;`. The first release that accepts `//` is not verified (one probe: `SELECT 1 // x` on 25.5) | *checked* (both sources) | fixed in H10 (every release of the matrix accepts `//`; goose gets the statements of the lexer) |
| A4 | **Hidden secrets are more than `PASSWORD '…'`, and can be part of a literal.** `SHOW CREATE` hides `kafka_sasl_password`, credentials in URLs (`'https://[HIDDEN]@host/x?X-Amz-Signature=[HIDDEN]'`), JDBC / ODBC / NATS (26.4), DataLakeCatalog (26.7), s3 credentials (26.8), setting values (26.9), HTTP dictionary headers, S3Queue legacy settings, URL passwords (26.10); the server's `query_masking_rules` also rewrite the text, and no session setting turns them off except the display-secrets path. `internal/ddl/canonical.go` treats only `PASSWORD` as hidden: a lock written on 25.5 for such an object does not match on 26.10 (a gap of H6). Proposed token rule: a literal with `[HIDDEN]` matches a literal equal to it with each `[HIDDEN]` as a wildcard | `src/Parsers/IAST.cpp:215-237`, `src/Common/SensitiveDataMasker.cpp:254`; tests `04648_url_secret_masking_forms`, `04510…`, `05233_broker_and_xdbc_credential_masking`, `04628…` | fixed in H10 (26.10 hides URL passwords, 25.5 does not) |
| A5 | **`data_type_default_nullable` applied by `CREATE` but not by `ALTER ADD / MODIFY COLUMN` before 26.10** (#124597): on 25.5–26.9 with that setting, migrations replayed and a fresh install give different types, and `check consistency` reports a false difference. Before 26.6 (#97572) `NOT NULL` columns became Nullable under `ON CLUSTER` or in a Replicated database. Contradicts DESIGN "what `CREATE` does is the environment's (the same on every install)" | `CHANGELOG.md:42` (*checked*), `:4089` | H10: reproduced on 26.8, named a server fact by `check consistency` |
| A6 | **An MV dropped and created again under the same name may lose its source edge on 25.5.** The edge source → MV is kept by **name** (`DatabaseCatalog.cpp:1190`, the UUID cleared in `DDLDependencyVisitor.cpp:192-195`): a late shutdown of the old MV dropped without `SYNC` can remove the edge of the new one. Matches bug #86413 ("an MV might not work if it was created, dropped and created again with the same name"), fixed in 25.9 and backported to 25.6.10, 25.7.6, 25.8.2 — no 25.5 backport in the changelogs of this repository (they stop at 25.5.9). Likely cause of the addendum of 2026-11-07 (an MV that loses its source edge); related: #98779 and #105029 (26.5) | `docs/changelogs/v25.6.10.16-stable.md`, `v25.8.2.29-lts.md`, `v25.9.2.1-stable.md`; a repro on 25.5 vs 25.8.2+ settles it | H10: reproduced under load (corpus, 25.5.11); every DROP is synchronous |

## B. DDL text, formatting, parsing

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
- **The settings that change the printed DDL are exactly those modhouse pins**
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
- **Printing changes between releases not in SERVER_FACTS:** a view / MV with `COMMENT`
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

## C. The catalog as an oracle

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
  an insert fires. modhouse takes `fires_on` only from dependents with engine
  `MaterializedView` (`ddl.firesOn`), so a plain view never gets an edge. Review comment
  and follow-up: [upstream/01](../upstream/01-dependencies-table-semantics.md). New.
- **On head (≈ 26.11) dependency arrays are filtered by grants** (no `SHOW TABLES` → the
  name is dropped; `StorageSystemTables.cpp:463-467`, test `05055_…`). A restricted
  deploy user silently loses edges: preflight checks the grant, or a missing external
  edge is unknown, not absent. New.
- **Teardown by the server:** `DROP DATABASE` drops in reverse topological order —
  loading dependencies from 26.2, referential ones from 26.8 (`CHANGELOG.md:5834`,
  `:2498`). On 25.5 modhouse keeps its own reverse order. A table read by a scalar subquery
  in a `CONSTRAINT` is a loading dependency from 26.10. New.
- **Lazy load per dictionary** (`dictionary_lazy_load` setting of a dictionary, 26.7) and
  `system.dictionaries.is_lazy` (26.10): the eager refusal looks at the dictionary first
  (moot: H11 removed sentinels, refresh loads dictionaries with their real values).
  Refines.
- **`allow_materialized_view_with_bad_select` relaxes only the `TO` target lookup and the
  column check** (`InterpreterCreateQuery.cpp:1430-1515`); never for RMVs; the source
  table is still required (its docs say otherwise; SERVER_FACTS observed code 60 — trust
  SERVER_FACTS). The server cannot be asked to accept a wrong order. Confirms.
- **`system.tables.metadata_version`** counts ALTERs of a ReplicatedMergeTree (0 for other
  engines; test `02989_system_tables_metadata_version`): `verify` compares it across
  replicas (`clusterAllReplicas`) to find a replica that has not converged (A2). New.
- **`system.dropped_tables`** lists objects dropped without `SYNC` for
  `database_atomic_delay_before_drop_table_sec` (480 s); `UNDROP` brings them back. A
  check before re-creating a name (A6), an undo window. New.

## D. Applying DDL, data flows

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
  (SERVER_FACTS addendum 2026-11-10).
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

## E. Versions, gates, testing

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
  read the table, not `SettingsChangesHistory.cpp`). modhouse can list the defaults changed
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

## Not verified

- The first release that accepts `//` comments (A3); whether `query_masking_rules`
  already applied to `SHOW CREATE` on 25.5 (A4).
- Whether the sequence of the addendum of 2026-11-07 (SERVER_FACTS) is bug #86413 (A6).
- Whether a CTE name or an unresolved name creates a phantom referential edge that the
  `DROP` probe of C trips over; the probe across databases and on the cluster scratch.
- Whether `SYSTEM PAUSE <table>` accepts `ON CLUSTER`; whether `distributed_ddl.*` server
  settings show in `system.server_settings` on 25.5.
- The first release with `system.settings_changes.type`, the `tier` column, and
  `compatibility` over MergeTree settings.
- Whether insert deduplication removes Kafka duplicates after a re-read (probably not).
