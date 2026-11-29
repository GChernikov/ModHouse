# Alternatives

How ModHouse relates to existing migration and schema-as-code tools. Facts about other
tools come from their documentation and repositories (see Sources); Atlas was studied
from documentation only, without a trial run.

---

## Positioning

| Tool | Model | ClickHouse | Gap for a ClickHouse DWH |
|---|---|---|---|
| goose | imperative, linear up/down list, library-first | dialect exists; version table is not cluster-aware | no desired state, modules, cluster handling, tests |
| golang-migrate | imperative up/down, CLI + library | driver with cluster option | same as goose; no tests, no modules |
| Flyway / Liquibase | imperative, JVM | community / limited | JVM stack, no handling of ClickHouse-specific objects, no data tests |
| Atlas | declarative schema-as-code + versioned, auto-planned migrations, lint, drift, tests | **Pro (paid) plan only** | see "Atlas in detail" |
| dbt (dbt-clickhouse) | SELECT-based transformation models | adapter | not for ingestion objects: Kafka engines, trigger MVs, dictionaries, ALTER / backfill migrations |
| clickhouse-migrations (Python), houseplant (Python) | imperative SQL migrations | native | migrator only; no desired state, modules, tests |
| Noibu/housekeeper (Go, GPL-3.0, v0.1.x, one maintainer) | declarative, auto-diff from SQL files (needs Docker), Atlas-inspired | native; `ON CLUSTER` only in dumps; state table not replicated; no RMV | generated plans, hand-written SQL limited to DDL (no backfills); no modules, `${VAR}`, down, lock, data tests — see "chkit and housekeeper in detail" |
| obsessiondb/chkit (TypeScript / Python, MIT, beta) | schema in a TS / Python DSL, generated SQL migrations + hand-written ones, drift | native; `ON CLUSTER`, replicated journal, waits for replicas | DSL instead of SQL files, Node runtime; no modules, `${VAR}`, down, data tests (lock since 2026-11-11) — see "chkit and housekeeper in detail" |
| PostHog/chschema (HCL, young) | declarative HCL, layered per environment, cluster drift | native | auto-diff; no module ownership or data tests |
| MooseStack | application framework (OLAP + streaming + workflows) | native | full-stack framework, not a schema tool for an existing DWH |

**Market observation.** The young ClickHouse-native tools all go the declarative /
auto-diff way. None offers multi-team ownership with layer checks, migrations proven
against a desired state, or data scenario tests. That is the gap ModHouse targets.

**Position.** Open-source, ClickHouse-native, hybrid model: declared desired state plus
human-written migrations that the tool proves equivalent, with modules, cluster awareness
and data tests built in. Complements dbt (batch marts) rather than replacing it.

---

## Atlas in detail

Atlas is the closest and strongest alternative. Studied from documentation only (no trial
run), November 2026.

### Licensing and cost

- ClickHouse is not in the free Starter plan (Starter: MySQL, MariaDB, PostgreSQL,
  SQLite); it needs Pro or a trial, and `atlas login` / `ATLAS_TOKEN`.
- Pro: from $9 per developer per month (max 50 seats); every developer contributing
  through CI needs a seat, bot tokens are not counted. Atlas Pipelines (managed CI/CD
  deployments) $59 per project per month incl. 2 target databases, +$39 per extra target;
  schema monitoring $39 per monitored database. Enterprise: custom, offline CI licences.
- Most of what matters here — lint, drift detection, testing, lineage, ownership
  policy — is Pro.

### Workflows

- **Declarative** (`atlas schema apply`): desired schema → diff against the live database
  → applied directly.
- **Versioned** (`atlas migrate diff` → `atlas migrate apply`): migration files are
  *generated* from the desired schema; `atlas.sum` protects directory integrity.
- Desired schema in HCL or plain SQL files; `atlas schema inspect` exports an existing
  database (HCL or SQL).
- A **dev database** is required to compute diffs (`--dev-url`, usually
  `docker://clickhouse/...`). In cluster mode the dev database must itself be a cluster —
  a single-node `docker://` URL does not work.

### ClickHouse coverage

- Tables (engines incl. `SharedMergeTree`, "custom engines", partitioning, ORDER BY,
  projections, TTL, codecs, indexes), views, MVs (own engine or `TO`), refreshable MVs
  (`refresh` with `expr`, `append`, `depends_on`), dictionaries, lambda UDFs, users,
  roles, grants, seed data.
- Kafka and other external engines are not documented as supported objects; the known
  workaround is `engine = sql("Kafka(...)")`. Secret settings are not written unless
  sensitive mode is on.
- Cluster: `?mode=cluster` (v1.1) adds `ON CLUSTER '{cluster}'`, `SYNC` on drops,
  `alter_sync = 2`, and keeps the revision table in `ReplicatedMergeTree`. Open issue
  reports that it affected only the versioned workflow; schema files using the `{uuid}`
  macro must contain `ON CLUSTER` explicitly.
- Table rebuilds (ORDER BY / PARTITION BY / engine / primary key change) copy rows into a
  `_tmp` table and `EXCHANGE TABLES`; rows written after the copy are lost (CH302). For
  `Replicated*` tables with a fixed Keeper path (built from `{database}`/`{table}`) the
  table is dropped and recreated **without data**; this used to be silently left out of
  non-interactive plans, now it fails unless `allow_recreate = true`.

### Safety, verification, tests (all Pro)

- **ClickHouse lint:** CH301 (column type change → mutation rewriting all parts), CH302
  (rebuild, possible row loss), CH303 (index / projection materialisation). Warnings by
  default. Plus generic destructive / backward-incompatible / naming analyzers and custom
  policy rules. No size-based cost estimate is documented.
- **Ownership policy (OW101/OW102):** in `atlas.hcl`, `allow` / `deny` rules map object
  patterns (`schema.object[type=...]`) to GitHub users and teams; checked by
  `atlas migrate lint` using `GITHUB_ACTOR` and the GitHub Teams API. Author-based
  (*who* may change an object), GitHub-only; ClickHouse support not stated.
- **Drift detection:** pre-apply check in `migrate apply` blocks deploys when the
  database differs from the expected state (from Atlas Registry); `atlas migrate drift`
  reports extra / missing / modified objects; continuous schema monitoring via an agent
  or scheduled CI, with Slack alerts. ClickHouse supported.
- **Column-level lineage** for ClickHouse in Atlas Cloud; `atlas cloud repo lingraph`
  exports JSON or OpenLineage.
- **Testing:** `atlas schema test` and `atlas migrate test` in `.test.hcl` files with SQL
  commands (`exec` with expected `output` / `match`, `assert`, `catch`, `external`,
  `script`, `cleanup`). `migrate test` can migrate to version N, seed data, migrate
  further and assert — i.e. it tests data migrations between versions.
- **No lock on ClickHouse:** deployments must be serialised outside Atlas.

### What ModHouse does that Atlas does not

| Area | ModHouse | Atlas |
|---|---|---|
| License / cost | Apache-2.0 incl. ClickHouse; no login | ClickHouse and safety features in paid Pro |
| Ownership model | **module-based**: which module may write *and read* which objects (`no_foreign_writes`, module dependencies, `depends_on`, private modules), unique names, prefixes; any CI | **author-based**: which GitHub user / team may change matching objects; writes only; GitHub only |
| Selective installation | module sets per environment | separate projects / environments, no dependency graph between parts |
| Migrations | written by engineers, proven equivalent to `schema/` | generated from the desired schema (equivalent by construction) |
| External engines | first-class schema files, `external` tag, skipped in CI without brokers | escape hatch, not a documented supported object |
| Concurrency | Keeper lock (v0.1, on by default in cluster topology) | none on ClickHouse |
| Tests | YAML contracts and scenarios with JSONL fixtures and expected JSON | HCL test files with SQL commands |
| Embedding | Go library, extension points | CLI, Terraform provider, Kubernetes operator |
| Takeover | `dump` + `adopt` with SQL preconditions | `schema inspect` + baseline |

### What Atlas does that ModHouse does not

Automatic migration planning; down migrations; HCL schema language; access control
(users, roles, grants) as code; ClickHouse-specific lint of risky changes; column-level
lineage; continuous drift monitoring with alerts; hosted registry, ERD and UI; testing of
data migrations between versions; many databases besides ClickHouse.

### Corrections to earlier assumptions

- "Atlas has no ownership model" — wrong: it has an author-based ownership policy (Pro,
  GitHub). ModHouse's difference is module-based read/write boundaries in any CI.
- "Atlas does not estimate migration risk" — partly wrong: CH301–CH303 flag risky change
  categories; what is missing is weighting by real table sizes.
- "Atlas has no data tests" — wrong: `schema test` / `migrate test` exist (Pro).
- Drift gate and object-level lineage exist in Atlas (Pro); ModHouse's drift gate (v0.2)
  and planned dependency graph are on par in idea, not ahead.

### Conclusion

Atlas Pro covers most migration mechanics and several of ModHouse's planned features
(drift gate, lineage, lint, data tests). ModHouse remains justified by:

1. **Free and open source for ClickHouse**, no login or per-seat licence in CI.
2. **Module model**: ownership of reads *and* writes, dependency graph, private modules,
   module sets — for a DWH shared by several teams; works in any CI.
3. **Human-written, proven migrations** instead of generated plans — no surprise
   rebuilds of large or replicated tables.
4. **External engines as first-class objects** and CI without brokers.
5. **Data-engineer-friendly tests** (YAML / JSONL / expected JSON) and embeddability.
6. **Lock** on ClickHouse (Keeper), on by default in cluster topology.

Marketing must not claim that Atlas lacks ownership, drift detection, lint or tests.

### Ideas taken from Atlas

- **Data migration tests** (seed at the base version → apply migrations → assert):
  extends `check consistency` with fixtures; valuable for backfills. Later.
- **Risk categories** CH301–CH303 as the first step of ModHouse's risk analysis, before
  size weighting. Later.
- **Out-of-order migrations** (Atlas "non-linear changes" analyzer): ModHouse must define
  behaviour when a migration with an older timestamp arrives after newer ones were applied
  — see open question in ROADMAP.

## chkit and housekeeper in detail

The two ClickHouse-native schema tools closest in spirit. Studied from repositories and
documentation (no trial run), November 2026 (chkit facts updated 2026-11-13 to beta.16, see
TOOLS_SURVEY section 14): chkit `0.2.0-beta.11`, housekeeper
`v0.1.10`. Question asked: could a modular DWH project use one of them instead of ModHouse?

### Facts

| | chkit | housekeeper |
|---|---|---|
| License | MIT | GPL-3.0 (linking into distributed proprietary code makes it GPL; separate binary is fine) |
| Runtime / distribution | TypeScript, Node ≥ 22 or Bun, npm; Python port in beta | Go, binaries, GHCR image, `go install` |
| Maturity | beta since 2026-02, ~500 commits, 3 main authors, 43 stars; vendor: ObsessionDB | since 2025-07, 180 commits, one main author, 8 stars, no commits since 2026-02; README: "WIP, focused on my own needs" |
| Desired state | TS / Python DSL (`table()`, `materializedView()`, …), view bodies as SQL strings | SQL files with `-- housekeeper:import` from `db/main.sql` |
| Migrations | generated from a diff against a snapshot (offline) + hand-written (`generate --empty`), plain SQL | generated from a diff against a Docker replay; hand-written SQL only if the parser accepts it: DDL, GRANT, SELECT — **no `INSERT … SELECT`, `OPTIMIZE`, `SYSTEM`** |
| Destructive changes | detected, blocked without `--allow-destructive` (exit 3) | refuses engine / cluster changes; no guard for drops |
| Down / rollback | no | no (down SQL computed internally, not written) |
| State | `_chkit_migrations`, `ReplicatedReplacingMergeTree` in cluster mode, per-statement progress, resume / `--retry` / `--abandon`, checksums | `housekeeper.revisions`, plain `MergeTree`, local to one node by design; per-statement resume; `housekeeper.sum` checked only in dev / diff |
| Cluster | `ON CLUSTER` added to all DDL, waits until all replicas agree; RMVs also get `ON CLUSTER` | `ON CLUSTER` only in dumped schema; no replica checks; RMVs not parsed |
| Objects | MergeTree family, Distributed, Kafka, views, MVs, RMVs, dictionaries, projections; no functions | tables, views, MVs (query change = drop + create), dictionaries, functions, roles, named collections; integration engines drop + create; no projections, RMVs |
| Modules, ownership, per-environment selection | no (one project; `--table` selector) | no (one entrypoint; several databases; separate configs per environment) |
| `${VAR}` in SQL | no (dictionary credentials written verbatim into migrations) | no |
| Drift / existing database | `drift`, `check --strict`; `pull` plugin imports a live DB (round-trip issues #466) | `bootstrap` dumps a live DB, snapshot as baseline without running DDL; no drift check against a live DB |
| Data tests | no (`assert_backfill` guards only) | no |
| Validation / CI | offline `generate`; `--json`, GitHub / GitLab examples | `schema compile`, `fmt`, `--dry-run`; no JSON |
| Library | JS / TS (`@chkit/core`), Python | Go, all of `pkg/` public, but GPL and unstable API |
| Concurrency lock | since 2026-11-11 (#716): claim rows in the journal, read back through `clusterAllReplicas`, heartbeat, validity checked before every request, `--break-lock` | no |
| Extras | codegen of TS types / Zod / Pydantic; some features need ObsessionDB cloud (managed backfills, engine rewriting) | SQL formatter, parser |

### Using one of them instead of ModHouse

Lost:

- modules with dependencies and selection by environment;
- `${VAR}` in migrations (topics, credentials per environment);
- all test layers: smoke, contracts, scenarios, module dependencies, consistency;
- down migrations;
- RMVs on exactly one replica (chkit adds `ON CLUSTER`, housekeeper cannot parse RMVs);
- backfills and data migrations (housekeeper);
- replicated state (housekeeper);
- human-written migrations as the primary model;
- chkit: data engineers write TypeScript; Node in the image that runs migrations;
- housekeeper: GPL and an inactive single maintainer.

Gained: no own tool to maintain; generated migrations for simple changes; chkit's mature
apply engine (statement resume, retry / abandon, replica wait, destructive guard), type
codegen and drift; housekeeper's formatter and `bootstrap`.

Neither can serve as an engine under ModHouse: housekeeper's GPL is incompatible with
embedding into an Apache-2.0 library, chkit is not a Go library.

**Conclusion:** neither replaces ModHouse; four ideas are taken (below).

### Ideas taken from chkit

- **Wait for all hosts after each `ON CLUSTER` statement** — v0.1
  (`distributed_ddl_output_mode = 'throw'`, timeout = failure; STATE_TABLES.md).
- **Destructive-change guard** with `--allow-destructive` — v0.2 (ROADMAP, Safety).
- **Resume a failed migration from the failed statement** (`--retry` / `--abandon`) —
  later; v0.1 keeps "re-run from the first statement".
- **Assertions inside migrations** (`assert_backfill`) — later.
- **Lock validity checked before every statement** (`assertHeld`) — taken 2026-11-13
  (`state.CheckLock`).
- **Outcome of a killed statement from `system.query_log`** (deterministic `query_id`),
  **statement fingerprints** for a resume, **server-default preflight**, the **cutover**
  recipe as a playbook entry — ROADMAP v0.2 ("From the tools survey of 2026-11-13";
  TOOLS_SURVEY section 14).

## Concurrency lock in other tools

| Tool | Lock on ClickHouse |
|---|---|
| goose | session locker only for PostgreSQL |
| golang-migrate | in-process flag only; maintainers recommend external coordination |
| Atlas | none on ClickHouse; serialize deployments yourself |
| Flyway | none on ClickHouse (the plugin logs "no concurrent migration supported") |
| Liquibase (MEDIARITHMICS) | `ALTER UPDATE LOCKED=1 WHERE LOCKED=0` with `mutations_sync`: no real compare-and-set |
| Sqitch, Alembic, Ptah | none on ClickHouse |
| chkit | claim rows in the journal (since 2026-11-11), validity checked before every request |
| clickhouse-migrations (Python) | opt-in `KeeperMap` lock with strict mode, TTL, heartbeat, `unlock`; stale takeover by a non-strict delete + insert (the race of `TestStaleLockRace`), and a lost lock does not stop the migration |
| py-clickhouse-migrator | best-effort lock in a `ReplacingMergeTree` table |

Usually the problem is solved one level up: a single migration job, GitLab
`resource_group`, GitHub Actions `concurrency`, a Kubernetes Job. ModHouse adds a Keeper
lock, on by default in cluster topology, to serialize deployments when multiple
container entrypoints can start together (see `DESIGN.md`).

---

## Library vs CLI: goose's ideology

goose is library-first: the core is `goose.Provider` (a `*sql.DB` plus an `fs.FS`,
usually `embed`), the `goose` binary is a thin wrapper, and teams with Go migrations are
expected to build their own binary.

ModHouse follows the same layering — the CLI is a thin wrapper over the public library —
with a different default:

- **CLI / Docker image is the primary way.** Migrations are SQL only, so a released
  binary fully covers data-engineering teams; no Go code in their repo.
- **Library** is for platform teams: custom rules, hooks, own commands (wrapper),
  applying migrations from a service or job (embedded), Go tests.
- Both paths share the engine and the file format, so a project can start with the CLI
  and move to a wrapper later without changing modules.

---

## Sources

- [Atlas: ClickHouse guide (Pro plan only)](https://atlasgo.io/guides/clickhouse)
- [Atlas: supported ClickHouse objects](https://atlasgo.io/guides/clickhouse/supported-objects)
- [Atlas v0.37: ClickHouse clusters](https://atlasgo.io/blog/2025/09/17/v037-databricks-clickhouse-and-migration-rules)
- [Atlas v1.1: native cluster mode](https://atlasgo.io/blog/2026/02/03/atlas-v1-1)
- [Atlas: feature compatibility (Pro features)](https://atlasgo.io/features)
- [Atlas: applying migrations, advisory locks](https://atlasgo.io/versioned/apply)
- [Atlas: Kafka engine issue #2828](https://github.com/ariga/atlas/issues/2828)
- [Atlas: pricing](https://atlasgo.io/pricing)
- [Atlas: ClickHouse cluster mode](https://atlasgo.io/guides/clickhouse/cluster-mode)
- [Atlas issue #3763: cluster mode and `{uuid}`](https://github.com/ariga/atlas/issues/3763)
- [Atlas: allow_recreate for ClickHouse rebuilds](https://atlasgo.io/changelog/clickhouse-allow-recreate)
- [Atlas issue #3685: replicated tables rebuild](https://github.com/ariga/atlas/issues/3685)
- [Atlas: migration analyzers (incl. ownership policy)](https://atlasgo.io/lint/analyzers)
- [Atlas: schema testing](https://atlasgo.io/testing/schema)
- [Atlas: migration testing](https://atlasgo.io/testing/migrate)
- [Atlas: drift detection](https://atlasgo.io/guides/drift-detection)
- [Atlas: schema monitoring](https://atlasgo.io/monitoring/overview)
- [Atlas: ClickHouse lineage](https://atlasgo.io/guides/clickhouse/lineage-graph)
- [Atlas ClickHouse skill (CH301–CH303)](https://skillhub.360.com/skills/ariga/atlas/atlas-clickhouse)
- [Atlas ClickHouse skill (no lock on ClickHouse)](https://tool.lu/vi_VN/skill/s/pCJ)
- [ClickHouse docs: schema migration tools](https://clickhouse.com/docs/resources/support-center/knowledge-base/tables-schema/schema-migration-tools)
- [golang-migrate ClickHouse driver](https://github.com/golang-migrate/migrate/blob/master/database/clickhouse/clickhouse.go)
- [golang-migrate cluster support PR #568](https://github.com/golang-migrate/migrate/pull/568)
- [golang-migrate issue #519](https://github.com/golang-migrate/migrate/issues/519)
- [zifter/clickhouse-migrations (KeeperMap lock)](https://github.com/zifter/clickhouse-migrations/)
- [PyClickHouseMigrator cluster mode](https://github.com/Maksim-Burtsev/PyClickHouseMigrator/blob/master/docs/cluster-mode.md)
- [Noibu/housekeeper](https://github.com/Noibu/housekeeper/) and [docs](https://noibu.github.io/housekeeper/)
- [housekeeper: parser (accepted statements)](https://github.com/Noibu/housekeeper/blob/main/pkg/parser/parser.go)
- [housekeeper: revisions table](https://github.com/Noibu/housekeeper/blob/main/pkg/executor/executor.go)
- [housekeeper: validation (unsupported changes)](https://github.com/Noibu/housekeeper/blob/main/pkg/schema/validation.go)
- [obsessiondb/chkit](https://github.com/obsessiondb/chkit/) and [docs](https://chkit.obsessiondb.com)
- [chkit: migrate (resume, multi-replica, destructive guard)](https://chkit.obsessiondb.com/cli/migrate/)
- [chkit: generate](https://chkit.obsessiondb.com/cli/generate/)
- [chkit: journal store](https://github.com/obsessiondb/chkit/blob/main/packages/cli/src/runtime/journal-store.ts)
- [chkit issue #463: concurrent runs](https://github.com/obsessiondb/chkit/issues/463)
- [chkit issue #466: pull round-trip](https://github.com/obsessiondb/chkit/issues/466)
- [PostHog/chschema](https://github.com/PostHog/chschema)
- [514-labs/moosestack](https://github.com/514-labs/moose)
- [juneHQ/houseplant](https://github.com/juneHQ/houseplant)
