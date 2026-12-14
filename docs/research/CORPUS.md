# Foreign schemas corpus

Stage H9 of the hardening ([ROADMAP.md](../ROADMAP.md)): open-source ClickHouse schemas
that ModHouse was not written for go through it as a team adopting ModHouse would take
them. The test is `TestCorpus` (`corpus_integration_test.go`, build tags
`integration,corpus`, `make test-corpus`), part of every environment of the CI matrix with
the default server configuration (`ci-env`, the jobs `integration`, nightly). Not on
the server configurations `odd` / `eager`: the schemas assume a default profile — with
`flatten_nested = 0` and `compatibility = '24.8'` (which allows an MV whose `SELECT`
does not match its target) Highlight's own migrations create such an MV, which ModHouse
refuses by design (`allow_materialized_view_with_bad_select = 0`). The files are fetched
from GitHub at a pinned commit into `MODHOUSE_CORPUS_CACHE` (default: the user cache
directory), never vendored; the file lists come from the tree of the commit.

## Steps, per schema and environment

1. The migrations of the schema run into database A, statement by statement, in the
   order its own tool runs them.
2. `dump` of A writes `schema/` of module `c`, whose migrations are those of the schema
   (the database name written as `${CH_DB}` where the schema names it).
3. `schema refresh` from an empty base (ModHouse replays the migrations) writes the
   objects from the migrations and `schema.lock`, and refuses a placeholder of the dump
   they write otherwise; the same refresh again writes the same `schema/` and
   `schema.lock` byte for byte.
4. `check consistency`: the migrations replayed by ModHouse equal a fresh install of
   `schema/`.
5. A fresh install into database B equals A (`diff`: the DDL and the tables each view
   fires on).
6. Adopt of A with the lock (`CheckSchemaLock`, no scratch database) passes.
7. **Data** (H13b, `corpus_data_integration_test.go`): A and B get the same rows in
   every root (a table nothing writes into): `generateRandom` with a seed of the table
   name (mixed with a random one in the nightly run, `MODHOUSE_CORPUS_RANDOM_DATA=1`,
   repeated with the logged `MODHOUSE_TEST_SEED`), the columns of a type it can generate
   (the others keep their defaults), the `is_deleted` column of a `ReplacingMergeTree`
   0 or 1, one insert of one thread. Every row takes one of six slots: its dates are
   within a minute of an anchor (the epoch, 1900 for `Date32` / `DateTime64`, a leap
   day, the end of a year, today, the end of `DateTime`), the other columns of the
   partition key one of six generated values. The test counts touched partitions and
   physical parts separately. The partition budget uses the number of reachable tables.
   The part budget counts each write through an MV, including multiple writes into the
   same target or through a chain of views, and a part of each of the two inserts in a
   partition both write into (a target partitioned by other columns); the partitions
   are those of one insert. The rows of the slots at the ends of the
   ranges are inserted on their own, after the others, with
   `materialized_views_ignore_errors`: an MV that cannot take the rows skips them in both
   databases, whatever the order of the views (an insert through views is not atomic;
   SERVER_FACTS.md, "An insert through views is not atomic"). The comparison runs with
   merges and TTL merges stopped. The test reloads dictionaries, refreshes RMVs, and
   compares every object that holds data (finalized aggregates, `FINAL`, sorted rows).
   Both databases must take the rows or both refuse them (a `CHECK` constraint: the
   setting does not hide a refusal of the table itself). An MV that refuses the rows in
   one database only is not reported as such: the comparison finds the data it leaves
   different, not the refusal, which goes unseen when nothing compared differs. A control — a third fresh install with the views on the roots
   detached — must differ from A. Known differences are listed with their reason
   (`corpusDataDiffs`).
8. **Consistency from the middle of the history** (H13b). The base contains a prefix
   of the migrations and the module configuration. The test builds a snapshot of the
   base, applies the remaining migrations, and compares the result with a fresh install
   of the full history. Nightly chooses a prefix using `MODHOUSE_CORPUS_RANDOM_CUT=1` and
   logs `MODHOUSE_TEST_SEED` for replay. For Highlight, it chooses among four prefixes
   validated on all six tested ClickHouse releases: 24, 49, 72, and 108 applied migrations.
   Separate cases assert the expected refusal at 65 on 26.8 (`logs_sampling_mv` needs
   `Environment` in its target) and at 112 on 25.5 (`sessions_joined_vw` references the
   dropped `Fingerprint` column). At 96, recreating `sessions_joined_vw` expands its
   projection with `HasComments` and `State`, which the equivalence check detects.

9. **Rules** (H16): `lint --base-ref` of the head against the empty base, every rule at
   `warning` (the model checks included, without layers), the findings logged
   (`FINDING <rule> <file>:<line>`) for review; the step fails only when lint cannot run.

The history of a schema was written without the policy of ModHouse: rule
`idempotent_ddl` is off for the corpus (its migrations create without `IF NOT EXISTS`).

### The findings of the rules (review of 2026-11-26, ClickHouse 26.3)

Every finding was read against its SQL. One kind was false and is fixed; the others are
true, as the rules mean them:

| Rule | Schemas | Verdict |
|---|---|---|
| `destructive_change` | Highlight, Laminar, Langfuse, Uptrace | true: the histories drop tables and columns and create tables again (`CREATE OR REPLACE TABLE`) |
| `non_idempotent_statement` | Highlight, Laminar, Plausible | true: `INSERT … SELECT`, `RENAME` and `EXCHANGE` of the rebuilds of tables, the `schema_migrations` rows of the Ecto dump |
| `single_writer` | Highlight, GitLab, Langfuse | true by the rule: tables written by several views on purpose (the key-value indexes of Highlight); a project allows them in `objects` of the module |
| `naming` | GitLab | true: two tables of the live dump are named `*_tmp` (`naming.forbidden`) |
| `stream_errors` | Trench | true: its Kafka table does not set `kafka_handle_error_mode` |
| `on_cluster` | Uptrace, cluster | true: five statements of its migrations have no `?ON_CLUSTER` (four `ALTER … ADD COLUMN`, the `Merge` table `tracing_data`): on a cluster of several shards the other shards miss them; the corpus cluster has one shard, where replication carries the `ALTER` |
| `aggregate_target` | GitLab | **false, fixed**: three views keep the latest state per key (`GROUP BY` with `argMax`, `max`) in a `ReplacingMergeTree`, which keeps one row per key; the lock now records `picks_rows` and the rule accepts a `*ReplacingMergeTree` target for such a view |

`examples/shop` and `examples/starter` with every rule at `warning`: `public_documented`
and `public_tested` on their public objects, true (the examples turn on only the rules
they pass).

## Schemas

| schema | licence | commit | files | runs on |
|---|---|---|---|---|
| [Langfuse](https://github.com/langfuse/langfuse) — LLM tracing | MIT (the migrations are outside `ee/`) | `b9529a9` | `packages/shared/clickhouse/migrations/canonical/*.up.sql` (56), rendered like `prepare-migrations.mjs`: unclustered on single, `ON CLUSTER '{cluster}'` and `Replicated*` on cluster; the block columns of 0048 are set by the `CREATE TABLE` (the ALTER is refused since the patch releases of December 2026, code 36) | 26.3+ (0039 needs a text index with tokenizer arguments: code 80 on 25.5) |
| [Highlight](https://github.com/highlight/highlight) — logs, traces, sessions | Apache-2.0 (the migrations are outside `enterprise/`) | `3bf0021` | `backend/clickhouse/migrations/*.up.sql` (144 of 146: the two `_readonly_` migrations create a user, a role and grants, which ModHouse does not manage); the block number column of 000107 is set by the `CREATE TABLE`, as for Langfuse | single, every release |
| [Plausible](https://github.com/plausible/analytics) — web analytics | AGPL-3.0 (fetched at test time, not distributed) | `31fc191` | `priv/ingest_repo/structure.sql`, an Ecto dump of the live schema: the dictionary created once (the dump has it twice) and moved before the tables whose `ALIAS` columns call it (26.x checks them), credentials added to its source (the test server has a password) | single, every release |
| [Umami](https://github.com/umami-software/umami) — web analytics | MIT | `559e3c6` | `db/clickhouse/schema.sql`, `umami.` replaced by the database | single, up to 26.3 (26.8+ refuses `website_event_stats_hourly`: plain columns outside the sorting key of an AggregatingMergeTree need `allow_dimensions_outside_sorting_key`) |
| [Trench](https://github.com/FrigadeHQ/trench) — event pipeline | MIT | `43add90` | `apps/trench/src/resources/migrations/v*.sql` (5), its `{kafka_*}` placeholders filled | single, every release |
| [Laminar](https://github.com/lmnr-ai/lmnr) — LLM observability | Apache-2.0 | `dc5f238` | `frontend/lib/clickhouse/migrations/<n>_*.sql` 1–72 of 78 in the order of the number (clickhouse-migrations), `default.` replaced by the database; from 73 on the views read the database of the PostgreSQL engine the application creates at boot, directly or through dictionaries over it (another database). The five dictionaries the application creates at boot over its own tables (`frontend/instrumentation.ts`) added as statements of the migration where a view first needs them (45, 46, 66), with credentials and the tables of their `QUERY` qualified. The four `CREATE FUNCTION` of 66 run in its own tool only: `schema refresh` refuses a function in a migration (global, not an object of the database; M0a, 2026-11-24), so a team taking it over creates them outside the migrations of ModHouse | single, 26.3 through 26.10 in the matrix. Migration 7 needs `dateTimeToUUIDv7`. From 26.11 (26.11.8.18, 26.12.1.1370), migration 28 fails with code 344 because it creates a vector similarity index on a `ReplacingMergeTree` table |
| [Uptrace](https://github.com/uptrace/uptrace) — tracing, metrics, logs | AGPL-3.0 (fetched at test time, not distributed) | `060d1cf` | `pkg/bunapp/chmigrations/*.up.sql` (8; the one Go migration drops the span metric views of its config, none by default), rendered like its migrator (`cmd/uptrace/command/ch.go`, defaults of `config/uptrace.yml`): unclustered on single, `ON CLUSTER '{cluster}'` and `Replicated*` on cluster, `--migration:split` as `;`; `tracing_data` (`Merge` over a regex) declared opaque; `all_keys` dropped from the three service graph MVs (their target has no such column: refused by default) and those MVs dropped after the last migration, which drops the table they read | single and cluster, up to 26.3 (26.8+ refuses `datapoint_minutes`, as Umami) |
| [GitLab](https://gitlab.com/gitlab-org/gitlab) — DevOps analytics | MIT (the dump is outside `ee/`) | `83dd573` | `db/click_house/main.sql`, a dump of the live schema (its migrations are Ruby: `db/click_house/migrate`), written for a `Replicated` database (no `ON CLUSTER`, no Keeper arguments, plain `*MergeTree` engines); the placeholders of its Rake task filled, one table of a dictionary `QUERY` qualified (rule `dict_query_qualified`); fetched from gitlab.com | replicated (two shards of two replicas), 26.3 (25.x: the refreshable views need the Keeper flag `create_if_not_exists`; 26.8+ refuses plain columns outside the sorting key of an `AggregatingMergeTree`, as Umami) |

Considered and not taken (the research of 2026-11-08 checked 13 candidates; Laminar and
Uptrace were taken on 2026-11-13):

- **SigNoz, Sentry Snuba, PostHog** — the DDL is generated by Go / Python code, not SQL
  files.
- **OpenReplay** — two databases and SQL functions (global objects): outside the one
  database a project of ModHouse manages; functions are a v0.2 topic.
- **OpenTelemetry clickhouseexporter, Helicone** — Go templates; users, roles and row
  policies.
- **ClickHouse docs datasets, ClickBench** — SQL inside Markdown, or one table.

## Coverage

What the corpus exercises, by the kinds of objects and flows of
[DESIGN.md](../DESIGN.md) (Kinds, placement and tags, Order). A gap names the test that covers
it instead.

| kind / flow | corpus | otherwise |
|---|---|---|
| MergeTree family: Replacing (with `is_deleted`), Aggregating, Summing, VersionedCollapsing | Langfuse, Highlight, Plausible, Umami | |
| Replicated engines, `ON CLUSTER` | Langfuse, Uptrace (clustered) | the matrix, examples/shop |
| a `Replicated` database on two shards: 149 tables, 60 MVs, 7 dictionaries | GitLab | `TestReplicatedCycle`, `TestReplicaDown` |
| `Null` table feeding MVs | Langfuse (`traces_null`) | |
| MV with `TO` | Langfuse, Highlight, Umami, Trench | |
| MV without `TO` (`.inner` table, `POPULATE`) | Highlight | `TestInnerTableSkipped` |
| Kafka → MV → MergeTree (a flow started in the tail) | Trench | an adoption rehearsal (data test) |
| plain views, dropped and created again | Highlight | |
| dictionary (`CLICKHOUSE` source by table or recursive `QUERY`, `COMPLEX_KEY_CACHE` / `DIRECT` / `HASHED`), `dictGet` in `ALIAS` columns and views | Plausible, Laminar | |
| CoalescingMergeTree, vector similarity indexes | Laminar | |
| projections, `ADD` then `MATERIALIZE PROJECTION` | Langfuse, Umami | |
| skip indexes (bloom_filter, minmax, ngram, tokenbf, text), `MATERIALIZE INDEX` | Langfuse, Highlight | |
| TTL, codecs, Map / Nested / JSON types, `SAMPLE BY`, `ALIAS` columns | Langfuse, Highlight, Plausible | |
| migration history: `ADD` / `DROP` / `MODIFY COLUMN`, `MODIFY QUERY`, `RENAME TABLE`, dropped objects | Langfuse, Highlight | |
| refreshable view | GitLab (three `APPEND`, in a `Replicated` database) | the zoo (`TestCrossVersionLock`, `TestMutatedKeywordCase`), examples/shop, an adoption rehearsal |
| `Distributed` / `Buffer` | — none in plain SQL | the zoo, `TestGraphEdgesAndClasses` |
| parameterised view | Laminar | the zoo, `TestGraphBareParameterisedViewInRMV` |
| `Merge` engine | Uptrace (declared opaque) | `TestGraphRefusesUnseenReferences` (refused unless opaque) |
| SQL functions, other databases, users and grants | — out of scope of v0.1 | `TestRefreshRefusesNonDatabaseObject` |

## Found by the corpus

- **Laminar and Uptrace (2026-11-13), 26.3:** all steps pass (data: Laminar 25 roots
  filled / 32 objects compared, Uptrace 7 / 8; consistency from migration 36 of 72 and 4
  of 8). On the way: Laminar's `clusters_dict` names its tables unqualified in a
  `QUERY` source and loads only where the default database of the source user is the
  one of the schema (`default` in Laminar's own setup) — `schema refresh` refuses it
  in a scratch database, as a dictionary of a real schema did; Uptrace's last migration drops
  `service_graph_edges` and keeps the three views that read it, which no fresh install
  can create — refresh refuses them (`DESCRIBE` of their `SELECT` fails); views
  referring to dictionaries the migrations do not create (Laminar's application
  creates them at boot) are refused, each named once now (it was once per
  reference: `ddl.Graph.Check`); a `DROP VIEW` without `ON CLUSTER`, written so by
  mistake in the preparation of the clustered Uptrace, left the views on the second
  replica, and the proof of order of refresh named them (code 630 on `ch2`).

- **Data (H13b), 26.3:** no difference of data between the database of a schema's own
  tool and ModHouse's fresh install but one: Plausible's `schema_migrations`, the journal
  of its own migrator, which the dump inserts — a fresh install runs no `INSERT` of a
  migration (reference data belongs in `schema/`, as a view over `VALUES`). Roots filled / objects compared
  with rows: Highlight 13 / 31, Langfuse 9 / 10 (two topic tables refuse random rows by
  a `CHECK`), Umami 6 / 9, Plausible 15 / 15, Trench 3 / 3; the control differs on every
  schema that has a view on a root (Plausible and Trench have none). Consistency from
  migration 28 of 56 (Langfuse, both variants), 72 of 144 (Highlight) and 2 of 5 (Trench)
  passes.

- A migration that qualifies an object with the database variable
  (`CREATE DICTIONARY ${CH_DB}.d`, as a team taking over Plausible writes it) was not
  recognised as a source of the object: `dump` could not bind the password from it and
  listed it to restore by hand. The lexer-based name parser now accepts `${NAME}.name`
  (`sqlfile.objectNameAt`).
