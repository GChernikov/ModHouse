# Server-side fixes and more CI rules: ideas to discuss

Status (2026-11-14): ideas recorded from a discussion with the user, **nothing decided**.
To be discussed later. Two questions:

- Is ModHouse solving the problem from the wrong side? Should ClickHouse itself turn a
  set of migrations into a schema that runs without losing data in streams?
- Which other CI checks would show that a migration or a schema is written well (rules
  of building a DWH)?

Facts marked *unverified* must be checked before anything is written on them.

## 1. Wrong side?

Partly yes. The hardest parts of ModHouse compensate for what ClickHouse lacks:

| What ModHouse does itself | Why it has to |
|---|---|
| Replays migrations in a scratch database to get the schema | A schema is only the result of a DDL history; the server cannot derive it without running it |
| Builds the object graph (lexer, probes, code 630) | `system.tables` has no complete typed graph (upstream task 01) |
| Order C, rule `one_view_per_stream` | Kafka / FileLog read as soon as their first MV exists; an MV sees only inserts made after it was created |
| Rule `rename_of_view_source` | `RENAME` of a source loses data silently (a server bug, upstream task 02) |
| Backfill on attach, partial `ON CLUSTER` | No atomic "create an MV and catch up with past data" |

The right place for these fixes is the server, but:

- **The version matrix.** Production runs 25.5. A server feature removes ModHouse code
  only once the oldest release of the matrix has it: late 2027 at best (upstream
  README). Until then ModHouse is needed in full.
- **The tool's own job stays:** journal, modules, `schema.lock`, rules, CI, adopt. The
  server does not replace them.

Conclusion proposed: both. ModHouse stays as it is and **detects server capabilities**
instead of assuming them: where the server can create a stream paused (B below), the
tail of order C is not needed.

Not recommended: declarative schemas (the server computes the diff and applies it).
ClickHouse maintainers have historically been against it, and an automatic diff of
engines holding data and of MVs is unsafe (research/ALTERNATIVES.md).

## 2. Pull requests to ClickHouse that would simplify the task

Already in [docs/upstream/](../upstream/README.md): 01 typed dependency graph (RFC),
02 the `RENAME` fix, 03 contract tests, 04 DDL queue race. New candidates, ordered by
value against how realistic they are. Each would become an upstream task file (05–07)
with phase 0 (check master and linked issues) first.

### A. A streaming source created paused (main candidate against stream loss)

- A setting at `CREATE` (e.g. `stream_start = 'manual'`) or at the database level:
  Kafka, FileLog, S3Queue, RabbitMQ and NATS do not read until `SYSTEM START`. The state
  is kept in the metadata and survives a restart.
- Then "create every MV, then start the stream" is safe for any number of MVs.
  `one_view_per_stream` and the tail of initiators are no longer needed, and re-creating
  one of several MVs no longer loses data.
- Close to what exists: `SYSTEM PAUSE` from 26.7 (#107476), but not persistent; related
  #125235 / #125247 (show `STOP` / `PAUSE` state in `system.tables`).
- Realistic: medium to high, a small extension of an existing mechanism.

### B. Schema from migrations in one command, without a cluster

- A "schema only" mode of `clickhouse-local`: accepts the DDL of any engine without
  external resources (Kafka without a broker, `Replicated*` without Keeper, `ON CLUSTER`
  ignored, dictionaries not loaded). Together with `--dump-schema` in dependency order
  (open PR #117784) it is exactly "build the schema from a set of migrations": offline,
  deterministic, no scratch databases on a server.
- *Unverified:* how much of this `clickhouse-local` accepts today. First task of phase 0.
- Realistic: medium, parts exist.

### C. Atomic backfill of an MV into an existing `TO` table

- *Unverified:* `POPULATE` is not supported together with `TO`. Atomic `POPULATE` exists
  from 26.8 (`materialized_views_populate_atomically`), only on the local insert path in
  an Atomic database.
- Wanted: `CREATE MATERIALIZED VIEW … TO t BACKFILL`, subscription and snapshot of the
  source at one point, no gap and no duplicates, also on `Replicated*`.
- Solves "Backfill on attach" (ROADMAP v0.2) and re-creating an MV on an upgrade.
- Realistic: low to medium, hard on replicas.

### D. Idempotency key for DDL

Open issue #95963. Solves the "unknown outcome" of a lost connection. Support the
existing issue rather than write a new one.

### F. A shorter confirmation delay of `ON CLUSTER`

Waiting for replica acknowledgements can dominate the client time for `ON CLUSTER` DDL.
*Unverified:* the cause (how the initiator polls the status of the task). If it is a
fixed poll interval, a notification or a setting would speed up every tool that runs DDL
on a cluster.

### E. Atomic group of DDL ("schema transaction")

Streams start at commit. The ideal, but almost certainly not accepted by the
maintainers. Not recommended: A gives most of the value.

## 3. More CI checks

Exists today: the rules of `lint` (DESIGN, "Validation rules"), `module_dependencies`,
`check consistency`; planned in v0.2: data checks of the upgrade path and the
destructive-change guard. Below is new. Many of these can be own rules as catalog
queries (ROADMAP v0.2, "Own rules as configuration"); only universal ones should be
built in. To decide per item: built in / example of an own rule / not taken.

### Migrations (dynamic, in `modhouse check`)

- **Idempotency.** v0.1 model: "a failed migration is re-run from its first statement,
  statements are idempotent". Check it literally: run every new migration twice, and
  break it after statement k and re-run. Expected: success and the same schema. Cheap,
  and tests exactly the model.
- **Round trip of `Down`.** `Up → Down` gives `schema(REF)`, `Down → Up` gives HEAD again.
- **Metadata-only or rewrite.** Run each `ALTER` in the scratch install with
  `allow_non_metadata_alters = 0` (SERVER_FACTS, "What the source says about applying
  DDL"). `plan` and CI show which statements rewrite data; a pair to "Size in `plan`".
- **Server version of CI equals production:** a warning when CI runs a release other
  than the one configured for production.
- **Breaking changes of public objects:** a column removed, renamed or retyped in a
  `public` object that other modules or contracts read.

### Rules of building a DWH (static or catalog queries)

Layers and the first model checks are decided for v0.1 (H15,
[DWH_LAYERS.md](DWH_LAYERS.md)); the rest stays here.

- **MV with `GROUP BY` into a plain MergeTree.** The aggregate is computed per insert
  block, so the result is wrong. The target must be Summing- or AggregatingMergeTree.
  Strong and common. *Decided 2026-11-15:* rule `aggregate_target` of H15 (outer query
  only, RMVs allowed by a policy; [DWH_LAYERS.md](DWH_LAYERS.md)).
- **AggregatingMergeTree:** `AggregateFunction` types of the target match the `-State`
  functions of the MV.
- **Reading Replacing- / CollapsingMergeTree in a view without `FINAL`, `argMax` or
  `GROUP BY`:** a warning.
- **`JOIN` in an MV with a plain table** (the right side is read on every insert): only
  dictionaries and the `Join` engine.
- **Cluster topology:**
  - every MergeTree is `Replicated*`, exceptions by policy;
  - targets of MVs need `deduplicate_blocks_in_dependent_materialized_views` (exactly
    once on retried inserts).
- **Kafka:**
  - the consumer group depends on the environment (`${ENV}`): two environments sharing a
    group split the stream between them;
  - `kafka_handle_error_mode = 'stream'` plus a dead-letter table;
  - `kafka_num_consumers` not above the number of partitions.
- **Types:**
  - `DateTime` with a time zone;
  - money in `Decimal`, not `Float` (by a name pattern);
  - no `Nullable` in the sorting or partition key.
- **Keys:**
  - no `ORDER BY tuple()` for fact tables;
  - partitions not too fine (daily partitions with a TTL of years);
  - a TTL on raw and staging layers (by tag).
- **Dictionaries:** `LIFETIME` set; names in `QUERY` qualified (an unqualified
  name loads only in the default database of the source user: SERVER_FACTS).
- **RMVs:**
  - chains through `DEPENDS ON`;
  - no MV on the target of a non-`APPEND` RMV (it never fires: SERVER_FACTS, "What the
    source says about applying DDL");
  - refresh interval consistent with its source.
- **Data catalog:** `public` objects have a `COMMENT` on the table and on columns.

## 4. Next steps proposed (not started)

1. Upstream task files 05 (stream paused, A), 06 (offline schema through
   `clickhouse-local` and `--dump-schema`, B), 07 (atomic MV backfill, C), each with
   phase 0.
2. ROADMAP v0.2: the list of section 3, split into built-in rules (idempotency, round
   trip of `Down`, MV with `GROUP BY`, Kafka group per environment, dedup in MVs on a
   cluster) and examples of own rules in the docs.
3. DESIGN: the principle "server capabilities are detected, not assumed"; with A the
   tail of order C is not needed.
