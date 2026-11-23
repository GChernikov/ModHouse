# 03. Stateless tests that pin the server behaviour modhouse relies on

Read [README.md](README.md) first. Kind of work: one PR to ClickHouse with tests only (no
server code), changelog category "Not for changelog".

## Why

A behaviour pinned by a test in ClickHouse's own CI is a contract in practice. A change
to it fails their CI, so it has to be deliberate: the test reference is updated in the
same PR, and that is visible in review and usually in the changelog.

modhouse relies on several behaviours that are either unpinned or pinned only
incidentally. Today a change to one of them would surface in modhouse's version matrix
weeks after a release, or in production. The point of this PR is to move that moment
into ClickHouse's PR CI.

Each test pins **one** user-visible fact through SQL only. That means no internal class
names, no log text, and no timing assumptions beyond what other stateless tests already
use.

## The facts

For each fact:

- *Use in modhouse*: what breaks if the fact changes;
- *Coverage*: the existing tests to check first;
- *Test*: what a new test does.

Add a test only where coverage is missing; list the covering test otherwise.

### F1. A streaming table is read only once all its views are ready, so it starts with the first one

- **Facts.**
  - A FileLog or Kafka table reads nothing while it has no materialized view.
  - With views, it reads once every one of them is ready. "Ready" is checked by
    `DatabaseCatalog::getReadyDependentViews`: the view exists and its `TO` target
    exists.
  - Hence a view created after the first one misses what was already read.
  - A view whose target was dropped holds the stream: nothing is read while it exists.
- **Use in modhouse.** The install order puts all views of a stream last, and rule
  `one_view_per_stream` refuses streams with several views. If a stream started reading
  without views, or ignored a view without target, a fresh install could lose the
  backlog.
- **Coverage.** Check these:
  - `02024_storage_filelog_mv.sh` and the other `0202x_storage_filelog_*` tests;
  - the Kafka integration test
    `tests/integration/test_kafka_bad_messages/test_mv_target_missing.py`, which pins
    "no consumption while an MV lacks its target" for Kafka;
  - the tests of #107476 (`SYSTEM PAUSE` for streaming engines).
- **Test** (`.sh`, FileLog: no broker needed).
  - Write 3 JSONEachRow files of 10 000 rows into a directory under
    `${CLICKHOUSE_USER_FILES}`, then create a FileLog table over it.
  - **Gate.** Create table `gate_t`, `CREATE MATERIALIZED VIEW gate TO gate_t AS
    SELECT id FROM src WHERE 0`, then `DROP TABLE gate_t SYNC`. Create MV `v1 TO t1`.
    Wait about 3 s: `t1` is empty. Then `DROP VIEW gate SYNC`, wait until `t1` has
    30 000 rows.
  - **First view.** On a second FileLog table create `v1`, wait until it has all rows,
    then create `v2`. `v2` stays empty.
  - Use the polling style of the existing filelog tests. This test is timing-sensitive;
    tag it as the filelog tests are tagged.
  - Probed by modhouse on 25.5, 26.3 and 26.10: with 0.5 s between creating two views
    the second got nothing. With no pause both sometimes got everything, a race.

### F2. An MV without its target fails every insert into its source; a dropped MV is skipped

- **Facts.**
  - `INSERT` into a table with an MV whose `TO` target was dropped fails with code 60
    `UNKNOWN_TABLE`, unless `ignore_materialized_views_with_dropped_target_table = 1`.
  - After `DROP VIEW mv`, inserts into the source succeed.
- **Use in modhouse.** Migrations drop an MV before its target; the playbook relies on
  the error to explain why the other order breaks producers.
- **Coverage.** `02932_materialized_view_with_dropped_target_table_no_exception`. Check
  that it pins both the default (error) and the setting (skip). Add only the missing
  half.

### F3. `EXCHANGE TABLES` and `CREATE OR REPLACE TABLE` keep MVs at the name

- **Coverage: complete**
  (`04240_exchange_tables_drops_mv_source_dependencies`,
  `04235_create_or_replace_source_table_view_dependencies`). Nothing to add; list them.
  `RENAME TABLE` is task [02](02-rename-mv-source.md).

### F4. `DROP` with `check_referential_table_dependencies = 1` refuses an object that a view, an MV or a dictionary depends on

- **Fact.** With the setting, `DROP` of a table fails with code 630
  `HAVE_DEPENDENT_OBJECTS` when any of these depends on it:
  - a plain view reads it;
  - an MV reads it in `FROM` **or in a `JOIN`**;
  - an MV writes into it;
  - a dictionary uses it as source (`TABLE` or `QUERY`);
  - a `DEFAULT dictGet` uses a dictionary over it.

  Dropping in reverse dependency order succeeds.
- **Use in modhouse.** `schema refresh` installs a schema into a scratch database and
  drops it in the reverse of the recorded order, with this setting on. A code 630 proves
  that the recorded order misses an edge. A server that stopped tracking one of these
  edges would make the proof pass vacuously.
- **Coverage.** Check these:
  - `02552_check_referential_table_dependencies`;
  - `04260_detach_permanently_referential_dep_check`;
  - `03802_storage_alias_referential_check`;
  - `04409_time_series_referential_dependencies`.

  Add the edge kinds of the list that none of them covers. The MV `JOIN` table and the
  MV `TO` target are the likely gaps.

### F5. An insert records every MV it fires in `system.query_views_log`, also when the MV writes no row

- **Fact.**
  - An `INSERT` into a table fires every MV on it, and through their targets the MVs
    downstream (a chain).
  - Each fired view is a row of `system.query_views_log` with the `initial_query_id`
    of the insert. That holds also when the MV's `WHERE` filters out every row
    (`written_rows = 0`).
- **Use in modhouse.** The data-flow probe of `schema refresh` inserts one row per table
  and reads `query_views_log` to learn which MVs an insert reaches. A view that is not
  logged when it writes nothing would look like a missing edge.
- **Coverage.** Search for tests that read `query_views_log` (`grep -l query_views_log
  tests/queries/0_stateless/*`). Check whether one covers a chain of two MVs and an MV
  with `WHERE 0`.
- **Test** (`.sql`, `SET log_query_views = 1`).
  - Build `src → mv_a (WHERE 0) → t_a` and `src → mv_b → t_b → mv_c → t_c`.
  - Insert one row with a fixed `query_id`, `SYSTEM FLUSH LOGS`.
  - Select `view_name, written_rows FROM system.query_views_log WHERE
    initial_query_id = …` sorted. Expect `mv_a 0`, `mv_b 1`, `mv_c 1`.

### F6. `DESCRIBE (SELECT …)` logs the full transitive set of tables in `system.query_log.tables`

- **Fact.**
  - A `DESCRIBE TABLE (SELECT * FROM v2)` where `v2` reads view `v1`, which reads
    table `t`, writes a `QueryFinish` row whose `tables` contains `v2`, `v1` and `t`.
  - The same holds when a view in the chain sets `allow_experimental_analyzer = 0` in
    its `SETTINGS`.
  - Not included (documented gaps, do not pin their absence): dictionaries used via
    `dictGet`, `joinGet` tables, tables under `Merge`, the destination of `Buffer`.
- **Use in modhouse.** The read probe of `schema refresh` learns what a view reads from
  that column, without executing the query.
- **Coverage.** Search for tests reading `query_log` `tables` with `DESCRIBE` or views.
- **Test** (`.sql`):
  - create `t`, `v1`, `v2`, and `v3` with `SETTINGS allow_experimental_analyzer = 0`;
  - run `DESCRIBE TABLE (SELECT * FROM v2)` and the same over `v3`, each with a fixed
    `log_comment`;
  - `SYSTEM FLUSH LOGS`;
  - select `arraySort(tables)` of each. Strip the database with `arrayMap` so the
    reference does not depend on the test database name.

### F7. An MV cannot be created before its source table

- **Fact.** `CREATE MATERIALIZED VIEW … AS SELECT … FROM missing` fails with code 60.
  That holds also with `allow_materialized_view_with_bad_select = 1`: the setting relaxes
  only the target lookup and the column check (its documentation says more; the code in
  `InterpreterCreateQuery.cpp` does not).
- **Use in modhouse.** "Retry until it installs" cannot find an order, and the order of
  the streams' tail relies on the source existing before its views.
- **Coverage.** Search the tests of `allow_materialized_view_with_bad_select`.
- **Test.** Both statements, each with `-- { serverError UNKNOWN_TABLE }`.

  If Phase 0 finds the docs and the behaviour disagree, add a one-line fix of the
  setting's description in `src/Core/Settings.cpp` to the PR. That changes server code
  text only; keep the category "Documentation" or split it into its own PR, whichever
  the maintainers prefer.

### F8. An MV dropped with `SYNC` and created again under the same name keeps its source edge

- **Fact.**
  - `DROP TABLE mv SYNC; CREATE MATERIALIZED VIEW mv …` with the same name leaves the
    source's `dependencies_table` listing `mv`, and inserts reach it.
  - That holds also with another MV on the same source dropped and created around it.
- **Use in modhouse.** Migrations re-create MVs this way (always `SYNC`). Bug #86413 lost
  the edge on 25.5 when the drop was not synchronous; it was fixed in 25.9 and
  backported to 25.6.10, 25.7.6 and 25.8.2.
- **Coverage.** Find the test added by the fix of #86413 (search the PR that closed it)
  and `05037_plain_view_dependencies_after_alter_recreate` if #92472 is merged. Add the
  `SYNC` variant only if missing.

## Phase 0: review the statement

1. For each fact, run it on `head` and on 26.8 LTS (docker images). A fact that does not
   hold on `head` is not a test: report it. It is a server change modhouse must know
   about, and maybe a bug for its own issue.
2. For each fact, find the covering tests (`grep -l` over `tests/queries/0_stateless`
   and `tests/integration`) and read them: does the reference pin the fact, or only
   touch it?
3. Output: a table "fact → covered by / not covered / does not hold", and the list of
   tests to add. If nothing is left to add, there is no PR.

## Phase 1: the PR

- **One PR, tests only**, one test file per fact. Names describe the fact, for example
  `NNNNN_streaming_engine_waits_for_all_views.sh`; numbers above the highest on master.
- **Each test starts with a comment of 2–4 lines:** the fact, and "external schema
  tools rely on it". No mention of modhouse needed.
- Every test must pass with `tests/clickhouse-test` locally, also with
  `--no-random-settings` and with randomised settings (the default), and in the
  "Replicated database" mode where the test is not tagged out of it.
- **Avoid flakiness:**
  - poll with a deadline instead of `sleep` wherever the fact allows;
  - for F1 the "nothing is read while gated" check needs a wait. Use the one the
    existing filelog tests use, and tag the test like them (for example
    `no-parallel` if they are).

## Acceptance

- The review table of Phase 0, approved by the user.
- A local branch with the tests, all passing. The PR text is prepared in
  `upstream-drafts/03-contract-tests.md`, and the PR is opened only after approval.
