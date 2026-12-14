# ModHouse — Design

Architecture and decisions. Formats are specified in [spec/](spec/); the release plan is
in [ROADMAP.md](ROADMAP.md).

---

## Decisions

| Topic | Decision |
|---|---|
| Module path / binary / image | `github.com/gchernikov/modhouse`, `modhouse`, `ghcr.io/gchernikov/modhouse` |
| License | Apache-2.0 |
| Go version | 1.26+ (the oldest Go release still supported upstream) |
| ClickHouse versions | 25.5 and newer (`server.MinVersion`); the tested releases and the rule of the CI matrix: [spec/VERSIONS.md](spec/VERSIONS.md), whose table a test keeps equal to `server.Tested` |
| API stability | `v0.x` — the CLI and file formats may change until `v1.0`; stated in README |
| Public packages | none: ModHouse is a binary, every package is under `internal/` (decided 2026-11-14); a Go API is opened later, part by part, when a use needs it ([Public API](#public-api)) |
| CLI framework | `spf13/cobra` |
| Migration engine | Own, in `internal/runner` (markers `-- +modhouse up/down`, goose's `-- +goose Up/Down` still read; not `pressly/goose`: research/GOOSE_REMOVAL.md): the statements of the lexer (`sqlfile.Statements`) of a section, one `ExecContext` each, in the order of ModHouse's plan (linear order and out-of-order are decided by the plan); the journal event after the last statement (`executed` / `reapply` with the content, `rollback`); on failure a `failed` event whose error names the statement (`statement 2 of 3 (line 14): …`, `down: ` for Down); schema files and repeatables run the same way without an event; no transactions; `rollback` / `reapply` run the applied `content`; per-query ClickHouse settings (`distributed_ddl_output_mode`, `connection.settings`) and the `log_comment` marker in the context; every statement logged at debug level |
| Logging | `log/slog`, logger injected by the caller |
| Configuration | `modhouse.yaml` with `${VAR}` expansion; precedence flags > `MODHOUSE_*` env > file > defaults; the library itself reads no env or files |
| State tables | own schema, default names `modhouse_versions`, `modhouse_lock`; no compatibility with earlier tools required |
| Topology | `single` and `cluster` |
| Layout | no phases: `schema/` flat or in any folders; kind from the server; a folder is a tag of what is below it and, named like a layer, its layer; tags propagate along references; what is special about an object in `objects` of its `module.yaml`; order of a fresh install from `schema.lock` ([Layout without phases](#layout-without-phases), [Order](#order)) |
| Variables | `${NAME}` from `vars` in config only; substituted by ModHouse before the statements are split; `$${` escapes; inside a string literal a value is escaped once per level of literals (H9: a password with a quote); goose ENVSUB is not used (it reads only the process env, blanks undefined variables and expands `$NAME` and `${X:-default}`) |
| Migration versions | UTC timestamps (up to 14 digits; shorter numbers for ported migrations), globally unique |
| Migration order | linear per module: out-of-order pending migration → `install` fails (`--allow-out-of-order` for dev); `migration_order` rule in CI; the errors name the version to exceed, the author renames the file |
| Section markers | `-- +modhouse up` / `down`, optional (a file without them is all Up); `+goose` still read, not mixed in one file; a malformed marker is a project error (MODULE_FORMAT, "SQL file processing") |
| Views, dictionaries, reference data | `schema/` plus a migration with `CREATE OR REPLACE`; small reference data a view over `VALUES` in `schema/` |
| Validation rules | built-in: project errors always checked, rules with one level each (error, warning, disabled) in config; a project's own rules as configuration in v0.2 (ROADMAP, "Own rules"), not Go code |
| Company conventions | not in the library; configuration in the consuming repo, recipes in examples |
| Down migrations | optional `Down` sections; `rollback` / `reapply` only where `allow_rollback: true` (set per environment by the consuming project; default false) — v0.1 |
| Auto-generated migrations | not supported |
| Concurrency | a lock in v0.1, on by default in every topology (`lock.enabled: true`), because v0.1 deploys via the container entrypoint and every instance runs `install`: KeeperMap on a cluster, generations of a table on a single server (no Keeper there by default); `--no-lock` per run |
| Test safety | scenarios (truncate + data) and scratch databases only where `test_environment: true`; read-only checks (`test --no-scenarios`, `verify`) anywhere |
| Drift gate | v0.2; against the last recorded schema fingerprint; refuses by default, `--allow-drift` overrides |
| Auto-adopt | `adopt.auto: true` lets `install` take over a database on first run (deploy via container entrypoint) — v0.1 |
| Logging | `--log-level` (default info) / `--log-format` (text \| json), stderr; results on stdout; progress lines per module / object / migration / tail |
| Timeouts | `connection.dial_timeout` 5s; `test --timeout` 10m per module; scratch cleanup 2m; no statement timeout by default |
| `schema dump` | an object keeps its file, a new one goes to the root of `schema/`; `schema refresh`: a changed object is the statement that defined it, with its placeholders ([Schema refresh](#schema-refresh)); a live database: built-in transforms on the tokens |
| `.inner*` tables | excluded from consistency, `diff`, `verify` extras |
| Rollback scope | `rollback --to V`: every version newer than V in every module, newest first, V kept (as `goose down-to`, symmetric with `install --to`); `--module` adds the modules that depend on the selected ones |
| Module selection | `--module` list, may be built from env (empty items ignored) — v0.1; `module_sets` — v0.2 |
| First adoption | inside the repository of an existing service (`dwh/`), flow unchanged; ModHouse makes no assumption about where modules live |
| Edited applied migration | error (checksum mismatch); `install` refuses |
| Version history | append-only event journal (`action`: bootstrap, adopt, executed, failed, rollback, reapply); state derived from the latest event; applied content stored for Down |
| Adopt safety | live objects compared with committed `schema.lock` (canonical DDL, [Comparison](#comparison)); a mismatch is shown as a diff |
| Partial failure | `failed` event; re-run from the first statement; statements must be idempotent (`idempotent_ddl` extended to ALTER ADD/DROP); on a cluster a statement is done only when all hosts executed it (`distributed_ddl_output_mode = 'throw'`, timeout = failure); no rollback of a run: a failed deploy goes forward, read back from the server by the `run_id` in the marker of every statement (guides/MIGRATION_PLAYBOOK.md, "If a deploy fails"), not by a report or a table of statements of ModHouse |
| Migration-only module | fresh install executes all migrations |
| Implementation | clean implementation from the spec; no code copied from the previous migrator |
| JSON checks in tests | over the ClickHouse HTTP interface (`connection.http_url`) |
| RMV placement | one copy in the cluster (built in for kind `rmv`), as `install` creates it; `replicas: one_per_shard` for an RMV that reads local tables, placed by its own DDL; `verify` checks either (the shard of a replica: its `is_local` row of `system.clusters`) |
| Multiple databases per project | not supported |
| Engine settings / external resource naming | not checked |
| Examples | `examples/` in this repo, run by CI; `modhouse init` generates projects from the same templates |
| Template repository, reusable CI components | later |
| Documentation | English, in `docs/`; versioned with git: `guides/` (how to use), `spec/` (reference: behaviour; a command starts with what it is for, as a card), VISION / DESIGN / ROADMAP (why and when) |

---

## Concepts

### Project and modules

- A project is a `modules_dir` with one or more modules. A directory without
  `module.yaml` and without sub-modules is one implicit module (level 0).
- A module has `name`, `depends_on`, optional `prefix`, `exposes` (the objects
  other modules may depend on; every one without it, none with `exposes: []`),
  `objects` (what is special about some of its objects: rules allowed with a reason,
  placement, opacity), `schema/`, `migrations/`, `tests/`.
- Who says what (decided 2026-11-27): `modhouse.yaml` holds the database and the
  policy of the project — connection, topology, which rules apply, the layers and the
  names — and names no object and no module; `module.yaml` holds the boundary of a module
  and what is special about its objects, the exceptions with their reasons included,
  as `-- +modhouse allow` of a migration is in the module too and `depends_on` decides
  as much; the folders of `schema/` classify objects (tags, layers), and survive
  `schema refresh`, which keeps a file where it is. Considered and not taken: policies
  selecting by kind / engine / folder in `modhouse.yaml` (the previous design: five
  places with four kinds of selectors gave objects properties, a folder selected in every
  module at once, one object could not be exempted), the same policies also in
  `module.yaml` (one mechanism in two files), exceptions in `modhouse.yaml` by object
  name (the root learns the objects of every module), a `layer` / `default_layer` of a
  module (a module is not a layer; a folder says it where the files are). Review of
  ownership is CODEOWNERS on `modules/*/module.yaml`, and `lint` notes every exception.
- Modules and layers are two boundaries, kept apart: a module is a boundary of
  ownership (who may depend on whom; the unit of install, rollback and review), a layer
  the direction of the data (raw → core → mart), and a public layer what applications
  read. One mechanism for both (the tags of Nx) was not taken: a layer installs and
  rolls back nothing. The parts are known elsewhere — `requires` / `exports` of Java
  modules and the `visibility` of Bazel for modules, deptrac and import-linter for
  layers, the access groups and contracts of dbt for what is public.
- Install order: topological sort of `depends_on` (DFS), name as tie-breaker.
- Module sets (`module_sets` in config, v0.2) select modules per environment; dependencies
  are added automatically.

### Install modes

| Mode | Detected when | Actions |
|---|---|---|
| fresh | no state tables | create state tables → apply `schema/` in order C (passive and triggers per module, one tail of initiators) → seed versions |
| managed | state tables exist | per module: bootstrap from `schema/` if not installed, otherwise apply new migrations |
| adopt | explicit `modhouse adopt` | check preconditions and that all `schema/` objects exist → create state tables → seed as a fresh install would; schema untouched |

Guards:

- **Unmanaged schema guard:** no state tables but `schema/` objects already exist →
  `install` refuses and suggests `adopt`.
- **Drift gate (v0.2):** before applying, `install` compares installed modules with the
  schema fingerprint recorded after the last successful ModHouse operation; differences stop the install (`--allow-drift` to override).
- **Verify after install / adopt** (`--no-verify` to skip).

### Topology

`Topology{Cluster, Replicated, StateEngine, InsertQuorum, Settings}`, built from the
config (`config.Options`).

- `single`: `MergeTree` state tables, no `ON CLUSTER`, the `on_cluster` rule disabled.
- `cluster`: `ON CLUSTER <name>` for service DDL, replicated engine from a template,
  `insert_quorum`; `verify` checks all replicas via `clusterAllReplicas`, with
  exceptions for single-replica objects (an RMV; `replicas` in `objects` of a module).
- `replicated`: a database with engine `Replicated`, whose log applies DDL on every
  replica in its order. No `ON CLUSTER` anywhere (the database refuses it; the
  `on_cluster` rule reports it), every object on every replica, the state tables on one
  explicit Keeper path for every shard, distributed DDL waiting for the active replicas
  only (`throw_only_active`): an inactive replica catches up from the log, so a run
  neither fails nor waits for it; scratch databases of the same engine (spec CONFIG.md,
  "Replicated mode"; SERVER_FACTS, "A Replicated database on two shards"). The files of
  a `cluster` project do not run unchanged here: a project is written for one of the
  two. ClickHouse Cloud is in v0.2.
- User SQL is never rewritten. A project is written for the topology of its production;
  development and CI of a cluster project use a ClickHouse "cluster of one" (one server,
  Keeper in-process, macros), so the same files run everywhere (`examples/shop`).

### Validation rules

Static (no database), of two kinds ([spec/RULES.md](spec/RULES.md)).

A **project error** is what is certain to fail or to give a wrong result: always
checked, no settings (naming one under `rules:` is a config error). `lint`, `check`,
`plan`, `install`, `adopt` and `reapply` stop on one before any change; only the
selected modules and their dependencies are checked, so a broken optional module does
not stop the deploy of another. "Certain" is strict: what the server can execute is a
rule.

| Project error | Checks |
|---|---|
| `section_markers` | the section markers of every SQL file are well formed: a mistyped `-- +goose Down` would run Down as Up (MODULE_FORMAT, "SQL file processing"); its exceptions (`-- +modhouse allow <rule>: <reason>`) are on a statement of a migration, name rules that exist and have a reason |
| `unclosed_quote_or_comment` | no string, quoted identifier, heredoc or block comment of an SQL file runs to its end: the server would fail the statement in the middle of a deploy (code 62) |
| `module_graph` | unknown dependencies, cycles, duplicate module names |
| `schema_lock` | `schema.lock` of a module lists every object of its schema files and nothing else (run `schema refresh`) |
| `migration_names` | migration file naming |
| `unique_versions` | migration versions globally unique |
| `migration_aliases` | an alias of a migration is one word, written once, unique in the project (MODULE_FORMAT.md, "Aliases") |
| `file_object_name` | schema file contains `CREATE ...` (any kind) of the object named by the file; the name can be a file name everywhere |
| `module_prefix` | objects of a prefixed module start with the prefix |
| `variables` | every `${VAR}` well-formed and defined |
| `unique_object_names` | an object name is declared once: one module, one file, no case-only twin, not a state table |
| `no_set` | no `SET` statement in SQL files: statements go one by one through a connection pool, a session setting would not reliably reach the next statement and could leak into later queries (ROADMAP, "Hardening follow-ups") |
| `module_objects` | every entry of `objects` in a `module.yaml` allows rules with a level for a reason, places its objects as the topology can (nothing in a Replicated database), and no two entries place one object differently (MODULE_FORMAT.md) |

A **rule** is everything else. It has one setting, its `level`: `error` fails
`lint` and `check`, `warning` is reported and does not fail them, `disabled` turns
it off. An exception only says "do not check here", always with its reason: `allow` of
an object in `objects` of its `module.yaml`, `-- +modhouse allow <rule>: <reason>` on a statement of a migration
(MODULE_FORMAT.md, "Exceptions"); there is no level per object. Rules never run in `install` or another command that changes the database, so a
rule never stops a deploy.

| Rule | Checks (the levels and the reasons: [spec/RULES.md](spec/RULES.md)) |
|---|---|
| `migration_order` | with `--base-ref`: migrations added since the ref are newer than the module's latest migration at the ref |
| `schema_lock_current` | every migration of a module is included by its `schema.lock` (`migration`, the newest one the schema includes): a newer one is a forgotten `schema refresh`, found without a database; `install` does not refuse it |
| `on_cluster` | statements of schema files and migrations whose verb accepts `ON CLUSTER` have it (cluster topology; an RMV or an object allowed it in `objects` of its module, also for a statement of a migration about such an object; the commands of a refreshable view take none; verbs pinned by a test against the server, clause found by the lexer) |
| `idempotent_ddl` | `CREATE` / `DROP` of tables, views, MVs, dictionaries and `ALTER ... ADD/DROP COLUMN, INDEX, PROJECTION` use `IF [NOT] EXISTS` |
| `non_idempotent_statement` | no `RENAME`, `EXCHANGE` or `INSERT`: they have no idempotent form, and a re-run from the first statement after a failure fails, swaps the tables back or duplicates rows |
| `hidden_secret` | no `'[HIDDEN]'` in a string of a `CREATE` or an `ALTER`: what the server shows instead of a password or another secret, written by the dump of a live database |
| `file_encoding` | every SQL file of a module is valid UTF-8: the server executes a statement with invalid UTF-8 in a literal and stores the bytes (SERVER_FACTS addendum 2026-11-24), so it is not a project error |
| `empty_migration` | a migration has a statement in its Up section: one without is journaled as applied and does nothing (a forgotten body). An empty or missing Down is not reported: such a migration stops a `rollback` |
| `placeholder_place` | in a module with `schema/`, a placeholder of a `CREATE` or a defining `ALTER TABLE` stands where `schema refresh` writes it back by its place: a setting, the TTL of a table, an argument of an engine that names a resource of the environment, a key of a dictionary `SOURCE`, the database variable (MODULE_FORMAT, "Where a placeholder may stand"; [Schema refresh](#schema-refresh)); a rule, not a project error: a module of migrations only is never refreshed, and `install` runs the statement. `schema refresh` refuses the placeholder whatever the level |
| `rename_of_view_source` | with `--base-ref`: the Up sections of the migrations added since the ref do not `RENAME TABLE` a table that materialized views fire on (`fires_on` of `schema.lock` at the ref or now): up to 26.3 the views stay with the name, on 26.10 neither table fires them and the inserts are lost with no error (SERVER_FACTS addendum 2026-11-10); `EXCHANGE TABLES` / `CREATE OR REPLACE TABLE` keep the views at the name. A view created on a table and the table renamed within the new migrations is not seen (the lock knows the names of now) |
| `materialize_after_add` | with `--base-ref`: an index or projection the migrations added since the ref add (`ADD INDEX` / `ADD PROJECTION`) is materialized by them too (`MATERIALIZE INDEX` / `PROJECTION` of the same table and name, in any of them, Up sections only): the server accepts the `ADD` alone, and the item covers only the parts written after it until they merge. A table allowed the rule in `objects` of its module, or one that the new migrations create (no old parts), is left alone (from the tools survey of 2026-11-13: chschema emits the `MATERIALIZE` as a manual step) |
| `one_view_per_stream` | a lazy streaming source (Kafka, FileLog, S3Queue, …: `graph.streaming_engines`) is read by at most one materialized view, by the `fires_on` edges of `schema.lock`: the source reads as soon as one view is ready, so the views created later miss a backlog on a fresh install, and a view dropped and re-created by a migration misses what the others consume meanwhile ([Order](#order); read it with one view into a table, attach the others to that table) |
| `mv_on_replace_rmv` | no materialized view fires on the target of a refreshable view without `APPEND` (`fires_on` and `to` of `schema.lock`): the refresh exchanges a new table with the target, so the inserts never reach it and the view receives nothing (SERVER_FACTS addendum 2026-11-24) |
| `duplicate_stream_group` | two Kafka tables do not read one topic of one broker list in one consumer group (`SETTINGS` or the arguments of the engine, from the canonical DDL, `${VAR}` substituted when defined; a named collection is not read): Kafka gives each message of a group to one consumer, so the tables silently share the messages. During a move to a new table it can be on purpose |
| `dict_query_qualified` | every table in the `QUERY` of a ClickHouse source of a dictionary names its database (the schema files: the canonical DDL drops the own database): the server looks an unqualified one up in the default database of the user of the source, also with `DB`, so the dictionary loads only for a user whose default database matches (SERVER_FACTS addendum 2026-11-24). `TABLE` without `DB` is the dictionary's database |
| `naming` | names match the pattern of `naming` in the config for their engine, else role (stream, raw), else kind, after the module prefix; a name with the pattern of something the object is not is refused; the built-in standard (`recommended`) or own patterns (nothing without patterns; not applied to the base of a scratch install) |
| `layer_order` | with `layers` in the config: an object reads only the layers its own may read (its own and earlier ones, or `reads`), by the references of `schema.lock` the server confirmed; the layer from the role (source, sink, pass-through: from the engine and the confirmed writes), the confirmed target of a view, else the hint: the layer prefix after the kind prefix, else a folder named like a layer; a hint that says another layer, and a layer folder inside another, are violations; unconfirmed references skipped with a note (docs/research/DWH_LAYERS.md) |
| `module_visibility` | the `exposes` list and the entries of `objects` of a module name its own objects (an opaque entry none of another module), and nobody depends on a module with `exposes: []` (a closed module); `module_dependencies` checks the references against the lists |
| `no_foreign_writes` | the statements of a module (schema files and migrations) do not `CREATE`, `CREATE ... TO`, `ALTER`, `DROP`, `TRUNCATE`, `INSERT`, `DELETE`, `UPDATE`, `RENAME`, `EXCHANGE`, `ATTACH` / `DETACH` objects of other modules (of their schema files, else created by their migrations); other databases are not checked; a `DETACH` of a view over a stream and its `ATTACH` later in the same section are a pause, not a change |
| `destructive_change` | with `--base-ref`: the Up sections of the migrations added since the ref that drop a table (not a view), drop a column, truncate or create a table again carry `-- +modhouse allow destructive_change: <reason>`; `install` does not refuse, `plan` lists them |

Model checks (static from `schema.lock`, disabled by default, turned on in `rules:`;
[spec/RULES.md](spec/RULES.md#the-data-model)): `aggregate_target`, `stream_consumed`, `single_writer` (`scope: all | raw`),
`unread_objects`, `stream_errors`,
`public_documented`; `public_contract` and `down_roundtrip` (the new migrations that all have Down go back to the base and forward to
HEAD, TESTS_FORMAT.md) run in `check consistency`
(columns of public objects at the base and now, from `system.columns`), `public_tested`
in the tests of `modhouse check` (what the contracts read, from `system.query_log`: the
query of a consumer reads what no static fact names). None reads SQL to
find a reference: what they use of an object is what the server told `schema refresh`
(kind, engine, confirmed references, `aggregates`, `table_functions`) or a clause of its
canonical DDL (TTL, engine settings, COMMENT).

Database-level (run by `modhouse test` after install): `module_dependencies`: objects depend only on their own module and declared dependencies, and of
those only on the objects their `exposes` list names. `layer_order`
checks the layers.

Validation is deterministic (topological order, name tie-breaker), collects all
violations, honours `--module`. Rule names are the identifiers used in `modhouse.yaml`
([spec/CONFIG.md](spec/CONFIG.md)).

### Verify

1. Objects of the selected modules from `schema/` (respecting `--skip-tag`).
2. **Missing:** every object exists; on every replica in cluster topology.
3. **Extra:** objects in the database declared by no module (prefix scope for prefixed
   modules; whole database when verifying all modules; service tables and `.inner*`
   excluded; configurable ignore list).
4. **DDL** (`--ddl`): canonical DDL compared with a fresh install of `schema/` in a
   scratch database.

### Impact analysis (v0.2)

`affected --base-ref REF`: modules changed since REF plus transitive dependants.
`test --affected` runs exactly their tests.

### Concurrency lock (v0.1)

On by default. A cluster locks with a `KeeperMap` table with strict-mode insert (CAS in
Keeper; requires Keeper and `keeper_map_path_prefix`); a single server, which has no
Keeper by default, with generations of a table: taking the lock is a `CREATE TABLE`
without `IF NOT EXISTS` of the next generation, which one run wins (decided 2026-11-28,
stage LK). Lock only when the plan is not empty; re-plan under the lock (later instances of
one deploy wait, re-plan and exit 0); TTL + heartbeat, a lock left behind taken over
by the next run (no command of its own: the SQL of the playbook in an emergency). Taken by
`install` (incl. auto-adopt), `adopt`, `rollback`, `reapply`. Details in [spec/STATE_TABLES.md](spec/STATE_TABLES.md).

---

## The server is the oracle

Target design of the v0.1 hardening (ROADMAP, stages H1–H9), decided with the user on
2026-11-04/05. Until the stage that implements a part lands, the Decisions table above and
[spec/](spec/) describe current behaviour; each stage updates spec/ with what it ships.
Every hard-coded guess of the current code, with the stage that removes it, is listed in
[research/GUESSES.md](research/GUESSES.md); the facts below come from
[research/SERVER_FACTS.md](research/SERVER_FACTS.md) and the survey of other tools from
[research/TOOLS_SURVEY.md](research/TOOLS_SURVEY.md).

### Principle

Every fact ModHouse needs about the server or the data model is, in this
order of preference:

1. **asked from the server** — catalog, engines, dependencies, macros, clusters,
   settings, grants, version;
2. if the server cannot tell, **a default in config** that a project can override
   (e.g. the list of external engines: `system.table_engines` has no such flag);
3. if even that is impossible, **a guess covered by a test against the server** in the
   version matrix, so that a change of ClickHouse breaks CI, not production.

A guess that cannot be verified fails loudly instead of degrading silently: an
unsupported environment (ClickHouse Cloud, a database engine other than the topology's,
missing grants, unknown macro) is detected before anything is applied.

### Support

- **Self-hosted first;** ClickHouse Cloud / managed must at least fail fast with a clear
  message, not half-apply.
- **Supported versions** (decided 2026-11-06): the two LTS releases ClickHouse supports
  (current and previous), the latest stable and the oldest release still run in
  production on every pull request, single node and cluster;
  nightly: the other stable release still in support, the previous LTS still common in
  production, and `head` as an early warning. The list follows ClickHouse's support
  table (`SECURITY.md`); intermediate releases are not optional — behaviour changes are
  not monotone (26.9 refuses `allow_experimental_analyzer = 0`, 26.10 rewrites it to
  `true`). The concrete list and the rule of updating it are in CONTRIBUTING.md.
- **Version check:** every operation with a database refuses a server older than the
  oldest tested release (preflight error, before anything is read or applied) and warns
  on a release outside the matrix (between, or newer); the list lives in
  `internal/server` and a test keeps it equal to the CI matrix.
- **Server configuration** (H9): the suite also runs on servers whose settings and
  default profile differ from the defaults — `docker/odd` (identifiers quoted
  `always` in `DoubleQuotes`, UUIDs and secrets shown, `compatibility = '24.8'` (with
  JSON turned on again),
  `flatten_nested = 0`, `default_table_engine = Log`, `log_queries` /
  `log_query_views` off, `asterisk_include_*` on; MergeTree defaults of the server:
  a default codec picked with a seed) and
  `docker/eager` (the same, and `dictionaries_lazy_load = 0`); CI: `odd` on 25.5
  cluster, `eager` on 26.10 single. What ModHouse reads is pinned (display settings on
  every read of DDL, logging on its probes, `data_type_default_nullable = 0` on the state
  tables) or dropped (the implicit indexes the server prints, H10); what `CREATE` does is
  the environment's, the same on every install against it — except that `ALTER ADD /
  MODIFY COLUMN` ignores `data_type_default_nullable` before 26.10 (Facts the design
  rests on). `data_type_default_nullable = 1` is not in the profile: the schemas of the
  tests would need nullable sorting keys; it is tested on the connection of the tests
  that need it (`TestConsistencyNullableProfile`, `TestEnsureUnderNullableProfile`).
- **Mutation tests** (H9): the same schema written or installed differently gives the
  same `schema.lock` — keywords in random case (the server's `formatQuery` decides what
  is a keyword; `MODHOUSE_TEST_SEED` reproduces a run), databases named like a table, a
  column, a literal of the schema or a keyword, variable values that are empty, equal
  or contain quotes and backslashes.

### Layout without phases

Phases were an ordering device of the previous migrator; ordering comes
from the dependency graph. Layout "C": `schema/` is flat or has any subfolders, any
depth; subfolders are for people (navigation, ownership) and never define order. The
name of a folder is a tag of what is below it, and a folder named like a layer gives
its layer: the place of a file classifies the object, as the layout of `tests/` gives a
test its kind, without a line of config. No backward compatibility with the
`NN_phase/` layout (it never reached production).

### Kinds, placement and tags

The kind of an object is what the server
says — `table`, `view`, `mv`, `rmv`, `dict`, `function`, `other` — plus its engine
(`source` / `sink` / `source_mv` / `sink_mv` were artefacts of `dump.phase_map` and
go). Built in: an RMV is on one replica and created without `ON CLUSTER`; the tables of
the streaming engines (Kafka, RabbitMQ, NATS, FileLog, S3Queue, AzureQueue) are tagged
`external`; every folder of a schema file is a tag. Other placements and exceptions are
in `objects` of the module (MODULE_FORMAT.md). **Tags propagate along references:** skipping an object skips everything that
references it (an MV over a skipped Kafka table cannot exist anyway), so a consumer MV
needs no tag of its own. The order class (passive / trigger / initiator, below) is
derived, not configured.

### Order

**Order is fixed once, in `schema.lock`,** never discovered at install time; manual
`depends_on` between objects is rejected. The graph is derived (static scan +
server cross-check, below) by `schema refresh` and proven by installing in that order. A reference neither the scanner nor the server can
resolve (a dictionary name built by an expression, a `Merge` regex, `remote()`) is
refused by refresh, never skipped: a missing edge is a silent data loss, a refusal is
a one-line fix. The scratch install of `schema refresh` itself, which has no proven lock yet
(a new file, a stale lock of the base revision), orders by the same rule over the
references the scanner finds in the schema files; the proof then checks the result.

**Order protects data, not only `CREATE`.** An MV is a trigger: it sees only inserts
made after it exists. If data enters a table before every trigger on it exists, the
triggers miss that data silently. The previous migrator encoded this in its phase order (MVs
after tables / views / dictionaries, Kafka MVs after plain MVs, RMVs last although
they sit in the middle of the chain). No surveyed tool handles it: they order objects
only so that `CREATE` succeeds.

**Initiators, defined without a list of them.** What writes data by itself is an open
set: RMVs (refresh on creation unless `EMPTY`), MVs attached to streaming engines,
self-filling engines (`MaterializedPostgreSQL`), one-shot writes at creation
(`POPULATE`, `CREATE TABLE … AS SELECT`, `CLONE AS`), engines
of future versions. What *reacts* to a write is closed: in ClickHouse only an MV fires
on an insert, and only `Distributed` / `Buffer` forward an insert to another table
(merges and mutations fire nothing) — a fact of ClickHouse semantics, guarded by a test
in the version matrix. Hence: **passive is known, everything else is active.**

- **passive** objects receive data only through `INSERT`: tables with an engine from
  the list of known passive engines (MergeTree and Log families, Memory, Null, Set,
  Join, Buffer, Distributed, KeeperMap, EmbeddedRocksDB, proxies such as URL / S3 /
  File / MySQL / PostgreSQL, …), views, dictionaries; **lazy streaming engines**
  (Kafka, RabbitMQ, NATS, FileLog, S3Queue, AzureQueue) are passive too — they read
  only once an MV is attached (verified for S3Queue on 25.8 / 26.10, SERVER_FACTS.md);
  the list is a config default (`passive_engines`);
- **triggers**: MVs whose source is passive and not a lazy streaming engine;
- **initiators**: everything else — RMVs (known to the server, `system.view_refreshes`),
  MVs attached to a lazy streaming engine, tables with an engine not known to be
  passive, statements writing at creation.

Misclassification is asymmetric: a passive object taken for an initiator is only
created later (harmless, nothing flows yet); an initiator taken for passive could lose
data. So only the passive list is maintained and an unknown engine — including one of
a future ClickHouse version — falls on the safe side; declaring it passive in config
takes it out of the tail. MVs need no classification of their own beyond their source:
they follow it by R1.

**Order of a fresh install ("C"):** modules one by one in `depends_on` order; inside a
module, in reference order (R1: an object after everything it references), passive
objects, then triggers; then **one tail for the whole run**: the initiators of every
module, plus anything that references an initiator by R1 (a view over an RMV without
`TO`), in module and reference order. Explained
in one sentence: *modules are installed one by one; flows start at the very end, when
everything is built.* Ties are broken by name.

**Levels, created in parallel** (2026-11-14). Within the part of a module (order C: its
passive objects and triggers) the level of an object is 1 + the highest level of the
objects of the part it references; what it references outside the part is done before
the part starts. A fresh or scratch install creates the objects of one level at a time,
`install.parallel` of them at once (default 4), each on its own connection and waited
for as one by one; a level starts when every object of the level before it is done, and
when objects of a level fail, the others of the level finish, their errors are returned
in plan order and the next level does not start. Nothing flows before the tail, so
creating the objects of a level in any order changes nothing for data. **The tail stays
one by one:** flows start there, and a failure stops the next ones from starting
(`TestPartialOnCluster`, ch2 stopped when the tail starts); it is a small part of an
install. Distributed DDL can spend more time waiting for host acknowledgements than
executing locally. The scratch installs of `check consistency` are
parallel too: their order comes from the references of the source files, which `schema
refresh` has checked against the server. The scratch installs of `schema refresh` itself
(and its proof), whose references are what it is about to check, stay one by one, and so
do migrations.

**R2 becomes a check, not an input of the sort** (R2: whatever writes into `T` must
come after every MV firing on `T`). With every initiator in the tail it holds for a
fresh install by construction. In v0.1 it is checked where order cannot help —
**cycles**: a trigger that must exist before an initiator which R1 forces to come
first — an MV over a self-filling engine (it misses the initial snapshot), an MV
reading from an RMV without `TO` (the first refresh bypasses it): `schema refresh`
fails with advice (`TO <table>`, `EMPTY`); for an engine merely unknown it is a
warning, silenced by declaring the engine passive; between two triggers (an MV over
an MV without `TO`) R1 wins with a warning, nothing flows during the install. Hand-written
migrations are not checked for this (ROADMAP, M0); the warning on attaching to a live
flow is in v0.2.

**Why per module and not one order over everything:** both start flows only at the
end, so they are equally safe. Per module keeps a module the unit of ownership — its
objects are created together, a failure is attributed to one module and leaves the
modules before it complete up to the tail, logs and `plan` group by module — and the
lock of a module holds only its own R1 edges and references along `depends_on`; what
it needs to know about neighbours are facts about itself ("writes into `T`", "fires on
`T`"). One global order by levels (passive of all modules → triggers of all → tail)
was considered: one uniform rule and wider levels for future parallel DDL, but
module-interleaved creation and logs. The two differ only in how ties are grouped;
switching later is cheap.

**Transparency:** every edge of the lock carries its reason (`after: {orders: ref}`),
every object its class (passive / trigger / initiator and why, e.g. "engine
`MaterializedPostgreSQL` is not known to be passive"); `plan --explain` prints for each
object why it is where it is (a graph export comes in v0.2).

**Considered and rejected:** R1 + R2 as hard edges of one global sort with "storage
before movers" ties (correct, but R2 edges point against `depends_on` — core's RMV
after reports' MVs — and the order of a module depends on the selection); creating
everything "paused" and starting flows at the end (needs rewriting SQL — `EMPTY` — or
server-wide `SYSTEM STOP VIEWS`, which hits other databases on a shared cluster; Kafka
consumers cannot be paused); ranks per kind or numeric folder prefixes (an
approximation that does not hold across modules, can be misplaced, and makes moving a
file change behaviour); a list of initiators (open set, fails unsafe on a new engine).

**Before H4,** bootstrap ran module by module. A refreshable view could process backlog
before downstream materialized views were created. ModHouse installs all triggers
before it starts these refreshable views and other initiators in the tail.

**Limits** (documented, not solved by ordering): flows that leave ClickHouse and come
back (produced to Kafka, consumed by another service, inserted back); external
writers (applications inserting during a fresh install must start after `install`);
an RMV whose watermark is time-based must tolerate an empty first refresh; rows a
migration inserts (reference data, a backfill) are not in a fresh install, which runs no
migration — reference data belongs in `schema/` as a view over `VALUES` (found by the data step of the
corpus, H13b: Plausible's journal of its own migrator); databases
with a replicating engine (`MaterializedPostgreSQL`, `MaterializedMySQL`) — ModHouse
does not create the database; **upgrades**: order C holds for a fresh install (and for
the objects a run creates); a hand-written migration that creates an initiator before
the trigger that should see its data is the author's responsibility: the order of
statements in a migration can be on purpose (ROADMAP, M0).

**A stream with several views** is what order cannot fix (H13a, SERVER_FACTS addendum
2026-11-10): a lazy streaming source reads as soon as every view it has is ready, so
it starts with the first of its views in the tail, and the views created after it miss
what it read (on 25.5 a view created 0.5 s after the first got nothing of 100 000
rows); a view is never created before its source. Rule `one_view_per_stream` refuses it
with the advice of the playbook (one view into a table, the others attached to that
table). Considered: a *gate* — a ModHouse view on the source whose target is dropped,
which holds the stream until every view exists (the server reads no stream while one
of its views lacks its target; verified on 25.5 – 26.10) — no schema change, but a
temporary object of ModHouse in the user's database, left holding the stream by a run
that stops between; v0.2 if a schema cannot take the fan-out table.

**Proof** (H13a, `flow_integration_test.go`): a backlog of JSONEachRow files waits in a
FileLog source before a fresh install of a two-module pipeline (stream → raw → MV into
an aggregate, an RMV over raw); every table equals an install whose data arrives after
it; a control that installs the module of the stream first must differ (it does: the
aggregate misses the backlog). FileLog has the readiness rule of Kafka and needs no
broker; the test servers of the cluster topology share `user_files`.

### Comparison

Comparison does not rely on the text of `SHOW CREATE` from another server: canonical DDL via server-side `formatQuerySingleLine` with pinned settings (the one-line form is the one whose round trip the server asserts; diffs are shown multi-line). Scratch databases
exist only in CI / locally: production may grant no `CREATE DATABASE`, so
`adopt` on production compares with the lock. The lock stores the **canonical DDL**
itself (one field; a hash is derived from it when needed), so a mismatch is shown as
a diff, and a lock written on another server version is re-canonicalised by the live
server's `formatQuery` before comparing. Equal canonical text means the same object;
text that differs only in parentheses (26.x keeps the ones of the statement, 25.x drops
the redundant ones) is the same object when the live server's `EXPLAIN AST` of both is
equal — the server's parser decides which parentheses matter, the rest of the text must
be equal because the AST hides `SETTINGS` values. An object the server itself changes at
`CREATE` per release (26.10 stores `allow_experimental_analyzer = 0` as `true`) is a
real difference: write the lock on the release of production. `make test-cross` (CI job
`cross`, nightly with the other releases) writes the lock of a project with every kind
and every known spelling difference on each release of the matrix and adopts it on
every other one.

### Schema refresh

No reverse substitution guesses (no value is searched for and turned into a
placeholder):

- **a placeholder has a place** (decided 2026-12-06): it stands only where refresh can
  write it back by an address of the object that no value can move — the value of a
  named setting, the TTL of a table, an argument of an engine by position (a list of the
  arguments that name a resource of the environment), a key of the `SOURCE` of a
  dictionary — or as the database variable (MODULE_FORMAT, "Where a placeholder may
  stand"). Elsewhere it is refused before anything is installed (rule
  `placeholder_place` before). Rejected: a placeholder in any string literal, which
  refresh could put back only by matching the values of the test server with the DDL;
  equal, empty or normalised values made that match pick the wrong place without an
  error. The places are found on the tokens, the same
  code for the text of the author and that of the server; `EXPLAIN AST` of the server
  checks the parts they fall in, on every version of the matrix;

- **unchanged = no migration touched it, and the server agrees with the lock:** the
  history (below) has the object as a schema file of the base created it, and no
  statement after it touched it; and its canonical DDL after the scratch install equals
  its `schema.lock` entry, the placeholders of the entry expanded with the values of the
  refresh, formatted by this server. The visible lock bindings must also match
  the history lexically; the HEAD file of an untouched base definition must
  retain the same bindings even when expanded values are equal. The file
  (placeholders, comments, formatting) and entry then stay verbatim. An object a migration touched is always written from its
  history (decided 2026-12-06 after the review of PR #19): equal DDL cannot tell that
  nothing changed — equal values hide `${M}` or `300` written where `${N}` was, the
  server hides a password, a copy carries the values of its source. The cost: the first
  refresh after a takeover (an empty base, every object made by the migrations of the
  previous tool) writes the objects from those migrations, not the files of the dump; a
  placeholder of `schema/` the replayed migrations write otherwise is refused (below).
  Comparing the file itself with the dump was rejected: `SHOW CREATE` adds what the file
  leaves to defaults (`index_granularity`, the columns of a view, the database of an MV
  target), so almost every table would count as changed. A file kept this way is still
  installed by the proof below: a file edited by hand without a migration fails refresh
  instead of surviving it.
- **a changed object comes from its provenance** (H11): the scratch install runs with the
  real values; its successful serial plans supply the original SQL of the scripts
  actually executed, without a separate history recorder. A pass of the lexer
  over them (`sqlfile.History`) follows each object through `CREATE` (an `IF NOT EXISTS`
  of an existing object is skipped), `DROP` (of one name or several), `DETACH` (an
  `ATTACH` of the name alone brings the object back as it was), `RENAME`, `EXCHANGE`
  and `ALTER` (a mutation or a partition operation does not change the definition) to
  the statement that defined it last; after a `REPLACE TABLE` or an `ATTACH` with a
  definition the object comes from the server, never from a definition before it. The
  file of a dropped object goes, a renamed object moves to a file of its new name in the
  folder of its old one:
  - a full `CREATE`, changed by nothing but its name: **the file is that statement** —
    a schema file of the base verbatim, a migration statement with the final name,
    unqualified, `IF NOT EXISTS` where `idempotent_ddl` needs it and `ON CLUSTER` where
    the topology wants it (not for an object allowed `on_cluster`); placeholders, comments inside it and statement-level `SETTINGS`
    kept;
  - `ALTER`ed after its definition, `CREATE … AS other` / `AS SELECT`, or no definition
    seen: dumped from the server (below), with what the server does not keep taken from
    the definition (`EMPTY` of a materialized view, the settings of a query in the
    `SETTINGS` of a `CREATE TABLE` that no `RESET SETTING` removed; SERVER_FACTS
    addendum 2026-11-24).

  **The placeholders, by place** (decided 2026-12-06, replaces the alignment of H11a and
  M0a): the lexical pass also keeps, per object and place (the value of a named setting,
  the TTL, an argument of the engine, a key of the `SOURCE`; `sqlfile.Places`), the text
  of the binding and the location of its last writer (a literal clears the
  binding): a `CREATE` writes every place, `MODIFY
  SETTING` and `MODIFY TTL` one, `RESET SETTING` and `REMOVE TTL` remove one, an `ALTER`
  of anything else writes none of them, an engine and a `SOURCE` have no `ALTER`. The
  text of each place with a placeholder replaces the value the server shows at that
  place, in the lock entry and in the file of an object dumped from the server
  (`ddl.Bind`); the lock entry retains the author’s text at those places without a
  second formatting pass. Comparison expands variables and canonicalizes the resulting
  SQL on the server. The lock keeps what canonical DDL masks as a whole (a password
  `'[HIDDEN]'`, so that comparing needs no secret; `'<path>'`); a URL, hidden in part,
  gets its placeholder and is compared in full. **No URL at a place reaches the
  formatter** (second review of PR #19): `format` and `explainAST` send a marker derived
  from its value and put the literal back after (`ddl.hideURLs`), the password of its
  userinfo `[HIDDEN]` as 26.10 shows it; the query is compared, so two datasets differ.
  A regex over the literal was rejected: an escaped quote broke it, and a `${` the server
  shows passed for a placeholder. Nothing is compared with a value, so the values of the test server may be
  empty, equal or normalised by the server (`0.950`), and a password the server hides
  comes back from the history. This composes the `ALTER`s into the places of the
  definition, which M0a had rejected as rewriting the semantics of `ALTER` outside the
  server: the semantics kept are four commands on named places, each a server fact of
  every version of the matrix (a setting written in place, a TTL replaced as a whole);
  the server still computes the DDL, the proof checks it, and the alignment had the same
  semantics without saying it (the later statement wins a slot) and lost placeholders
  silently when values were equal (research of 2026-12, 16 of 32 cases). **Refused**
  (the object, the file and the line of the statement): a placeholder in a definition
  that is no full `CREATE` (`CREATE … AS`, `REPLACE TABLE`, `ATTACH`); a copy (`CREATE
  … AS`, `REPLACE TABLE … AS`) with remaining inherited bindings outside the supported
  `CREATE TABLE … AS` settings and TTL (also through a chain of copies). The supported
  places are restored by address, like a full definition, including later supported ALTERs;
  an explicit engine on `CREATE … AS` inherits no storage places, and literal overrides and
  resets may clear inherited bindings. Unresolved bindings of a source, even a migration-only
  dependency, follow copies including those with an explicit engine (columns can be inherited);
  both BASE and HEAD schema files of refreshed modules are checked for misplaced placeholders; a
  placeholder of a file in `schema/` that the written file does not hold, when the
  scratch install did not run that file as it is (a base without `schema.lock` after a
  takeover, a file edited after the base): checked on the written file whatever wrote it
  (`provenance.checkFileBindings`; a file kept verbatim is that file); a place the history writes a
  placeholder to that the DDL of the server does not show (another number of engine
  arguments); a `RENAME COLUMN` of a column the TTL with a placeholder names, unless a
  `MODIFY TTL` writes it again after; a file that would hold a value the server hides
  that no placeholder replaces (`'[HIDDEN]'`). An unknown attachment or an external or
  untracked copy is instead imported from the server as concrete DDL: no variables
  are invented, and the existing checks still protect known author bindings.

  Rejected: the second install with sentinel values of H5 (`__modhouse_<NAME>_end__`):
  a dictionary could not load at `CREATE` with a sentinel password, a sentinel outside a
  literal does not parse, the server parses some literals (`'${N}'`), and what a
  sentinel could not carry (a password, a number) was bound back to the sources by its
  value or listed to restore by hand.
- **the proof**, always, also when no file changed (decided 2026-11-23, M0a): the
  written `schema/` and `schema.lock` of the refreshed modules are installed into a
  second scratch database with the same values using the normal lock-based
  fresh-install plan. All managed objects of the installed databases, including
  dependencies, are compared with the history by the comparison used by `Diff`, the comparison of `check consistency`
  (canonical DDL, objects on one side only, the tables a view fires on); the lock entry
  of every object not kept verbatim, its placeholders expanded, must equal its object
  too. Generation uses the graph's server catalog; the second database is
  independently read with SHOW CREATE. Finally the refreshed objects are dropped
  from the first database in reverse of the actual second install plan.
  This proves the serial order, not every parallel schedule: the server graph
  checks and integration tests of parallel installs complement it.
  Generated complete definitions and their visible lock bindings must also
  match the history lexically, even when different variables have equal values.
  A difference fails refresh naming the object (`ProofError`, exit 2) and nothing
  is written. A file kept verbatim that differs was edited without a migration; the
  error says so (write a migration and run refresh, or revert the edit) instead of
  overwriting the author's work. The shortcut "the install ran this file" went: a file
  the install ran is the file of the base, not necessarily what the history ends with
  (after a `REPLACE TABLE` the history does not follow). Every refresh costs two
  installs. The proof finds what a lexer cannot know: a server fact such as
  `data_type_default_nullable` (a column added by `ALTER` is not Nullable before 26.10,
  the `CREATE` of the file makes it Nullable). Not caught: a file edited by hand whose
  object a migration also changes is rewritten from the history and the edit is lost
  (it never reached a database: it had no migration); `schema/` of an installed module
  is written by refresh, not by hand.
- **the dump of a live database** (`schema dump`, an object without a definition in the
  history) has no history: the server's DDL by the built-in transforms on its tokens
  (the database of an object of the database stripped, as `Normalise` does). Since
  2026-12-06 the dump writes placeholders itself at the places that name the environment, by the place, not by a value: a value
  the server hides (`'[HIDDEN]'`) becomes a variable the operator gives, an address of a
  service (a list of settings, the address argument of the engines of
  `sqlfile.Places`, the `HOST` and `URL` of a `SOURCE`) a variable with its value, named
  after the object and the place. What was rejected (2026-11-26) is finding a value in the text (`ReverseVars`), which a place does
  not do. First opt in (`--portable`), since 2026-12-14 the only dump: a plain one over a
  module with variables wrote the values of its source over them, and one forgotten flag
  lost them. The database variable stands for a database of this server alone: the same
  name on another server (a `SOURCE` the server has no dependency for) gets its own. A URL is a variable without a value (its credentials
  or query may hold a token), and never reaches the formatter; only the database
  variable the dump writes itself counts as a placeholder in a value; a value the
  server hides at no place (the argument of a parameterised view on 26.11+) refuses the
  dump, which writes nothing; the catalog gives the dependencies the target must
  have (a cluster, a storage policy, a named collection), and an engine or a source the
  dump does not know is listed to check by hand: no classifier of secrets in any text.

- **one generator, two sources of placeholders** (studied 2026-12-14): `schema refresh` and
  `schema dump` share the catalog, the graph, the transforms (`Engine.serverFile`), the
  addresses of the places (`sqlfile.DefinitionPlaces`), the one function that writes a text at
  an address (`ddl.Bind`) and the loop that makes the files and the lock (`Engine.dumpTables`),
  which asks one of two for the SQL of an object: `provenance.write` (the history) or
  `Engine.liveDumpFile` (the catalog, the previous file, the portable places). None of these
  calls a migrator or reads a journal, and the second needs no history. A common model of the
  evidence of both (bound, literal, removed, unknown) was drafted and left out: it added
  code and removed no rule. What looks alike differs on purpose:
  - a literal of the history is the author's word and stays; a literal of a previous file says
    nothing, and the dump still makes an address a variable;
  - a place that is gone loses its placeholder in both, but the history knows why, and the dump
    refuses every place except a setting and a TTL;
  - refresh compares the text of placeholders and never a value; the dump has only the values of
    the live objects to check an old placeholder with;
  - refresh binds the lock entry first and refuses before it asks the server for the file; the
    dump needs the DDL of the server to know the places at all. One call that binds both broke
    this order.

- **initial data** (decided 2026-12-14): the rows of a small table as a part of a module whose
  migrations another tool runs, for its journal. Declared, never found; text the server writes
  and reads exactly, sorted by bytes; tied to the DDL in `schema.lock`, which then has a version
  an older release refuses. Restored last and read back from every replica. Nothing may reference the
  table, so the order of an install does not change. Every other command refuses the module
  rather than leaving the rows out. Why each:
  [DECISIONS.md](research/external-schema-bootstrap/DECISIONS.md).

### Unknown object kinds

Any `CREATE` ModHouse does not model is an opaque
object (ordered, verified for presence where the server lists it, an initiator unless
proven passive) instead of a rejection — `WINDOW VIEW` and `LIVE VIEW` included:
experimental, gone in 26.10, where the parser instead knows `MASKING POLICY`,
`WORKLOAD`, `RESOURCE`, `HANDLER`, …; kinds come and go between versions. SQL
functions and named collections as first-class objects come in v0.2 (ROADMAP,
"Hardening follow-ups"); RBAC and row policies stay out of scope (another tool's job).

### One database per project

The catalog is read with
`currentDatabase()`, the dump strips one database, the config has one
`connection.database`; a project spanning databases (`raw`, `staging`, `marts`) is out
of scope until v0.2 (several projects meanwhile).

### Naming and files

- **one object per file, file stem = object name;** names are literal (no
  placeholders: environments are separated by databases, not by name prefixes);
- **identity = namespace + name, never the path:** tables, views, MVs and
  dictionaries share one namespace (as in `system.tables`), functions have their own
  (lock key `function:<name>`); moving a file between folders does not change the
  object, `schema refresh` keeps files where they are and puts new objects into the
  root of `schema/`;
- **the lock holds kind, file, direct dependencies (`after`) and canonical DDL** of every
  object; the install order is computed from `after` (stable topological, ties
  alphabetical), not stored, so a merge request shows changed dependencies, not a
  reshuffled list:
  ```yaml
  objects:
    orders:   {kind: table, file: orders.sql, ddl: …}
    v_orders: {kind: view, file: v_orders.sql, after: {orders: ref, dict_currency: ref}, ddl: …}
  ```
- **references resolve by name in the own database:** `dict_currency`,
  `db.dict_currency` and `${CLICKHOUSE_DB}.dict_currency` are the same edge; a name
  the project does not define (another database, an unmanaged object) is an external
  node: not ordered, its existence checked before applying;
- **collisions refused by `lint`:** the same name twice in a namespace (across
  modules and folders; `unique_object_names`), names differing only in case
  (case-insensitive file systems), a schema object named like a ModHouse state table;
- **names that cannot be file names** (`/`, `:`, spaces, a leading dot, longer than
  255 bytes) are refused by `lint` with a clear message (percent-encoding the stem
  comes in v0.2);
- **naming conventions are config, not code:** optional rule `naming` with patterns by
  kind, role and engine (`naming: {standard: recommended, engines: {RabbitMQ: "rmq_*"}}`),
  checked against the kind, the engine and the edges in the lock (the path no longer
  shows the kind). Roles are found in the graph: a stream is a table of a streaming
  engine (its pattern may name the engine, `{engine}_*`: one rule for every broker), a
  raw table the target of a view that fires on one; an object takes the
  pattern of its engine, else its role, else its kind, and a name with the pattern of
  something it is not is refused. Not applied to the base revision of a scratch install
  (the base was named before the rule).

### Facts the design rests on

Verified on 24.8 / 25.3 / 25.8 / 26.10 ([SERVER_FACTS.md](research/SERVER_FACTS.md)):

- No single server source covers the dependency graph. `system.tables`
  `loading_dependencies_*` covers dictionary sources (table, view, QUERY) and
  `DEFAULT dictGet`; `dependencies_*` covers MV sources (reverse direction); the MV
  target (`target_table`) from 26.8. Not covered: view → view / table, `dictGet` inside views, UDFs,
  JOINed tables of MVs, RMV `DEPENDS ON`, Distributed / Merge underlying tables,
  `joinGet`, the destination of `Buffer`. The columns are the same on every replica of
  an `ON CLUSTER` install, also after a restart (25.3, cluster of two).
- A probe `DESCRIBE (SELECT …)` / `EXPLAIN PLAN` logs the full transitive set of tables
  in `system.query_log.tables` on every version, including views that turn the analyzer
  off. Dictionaries via `dictGet`, UDFs, `joinGet` tables, the tables under `Merge` / `merge()` and the
  destination of `Buffer` are not logged by such a probe.
- An insert fires every MV on the table and, through their targets and `Distributed`
  destinations (foreground insert), the MVs downstream, also when an MV writes no row;
  `system.query_views_log` records each with the `initial_query_id` of the insert, on
  every version: the data-flow probe of `schema refresh` rests on it. A `Buffer` is
  flushed in the server's context, also by `OPTIMIZE`: the views behind it are logged
  only when the server's default profile has `log_query_views` (H9, server config
  `odd`), and they fire at the flush, not with the insert. The probe does not insert
  into a `Buffer` (its destination is probed) and expects no view behind one.
- `EMPTY` of a refreshable view is not kept in its stored DDL (`SHOW CREATE`,
  `create_table_query`); only the source tells whether the first refresh was deferred.
- `dictGet` / `dictHas` refuse a non-constant name (codes 43 / 44) but accept a
  constant expression (`concat('d_', 'a')`, `currentDatabase() || '.d'`); for a view
  such an edge is recorded nowhere.
- CREATE-time validation does not catch: dictionary sources, RMV `DEPENDS ON`, MV `TO`
  target on 24.8 / 25.3 (and on 25.8+ with `allow_materialized_view_with_bad_select=1`),
  Distributed / Merge underlying tables, parameterised views, UDF bodies. So "retry
  until it installs" cannot find the order, only a safety net.
- `SHOW CREATE` is byte-identical across versions except: RMV gains `DEFINER … SQL
  SECURITY DEFINER` on 25.3+; 26.10 rewrites `allow_experimental_analyzer = 0` to
  `true`; on 25.x+ named Tuple / Map types are multi-line unless
  `print_pretty_type_names = 0`. `show_table_uuid_in_table_create_query_if_not_nil = 1`
  adds UUIDs. `formatQuery` is idempotent on every version and reproduces
  `SHOW CREATE` on the same version.
- SQL UDFs are inlined into stored view definitions; the UDF name survives only in
  `query_log.used_sql_user_defined_functions` of the `CREATE` (25.8+) and in the source.
- Macros stay unexpanded in `SHOW CREATE` / `engine_full`; expanded values only in
  `system.replicas`.

---
- The probes of H10 (2026-11-09, SERVER_FACTS "The probes of H10"): the server reads
  `//` as a comment on every release of the matrix, and goose cuts a statement at a
  line that ends with `;` in a comment or a multi-line literal — the runner executes
  the statements of the lexer, so validation and execution split alike.
  `ALTER ADD / MODIFY COLUMN` ignores `data_type_default_nullable` before 26.10 (and
  `NOT NULL` under `ON CLUSTER` became Nullable before 26.6): on such a profile replayed
  migrations and a fresh install differ, which `check consistency` names a fact of the
  server. An `ALTER ON CLUSTER` of a `Replicated*` table runs on one replica per shard:
  ModHouse waits for all (`alter_sync = 2`; mutations stay asynchronous: a synchronous one
  would hold the distributed DDL queue of the cluster). An MV dropped without `SYNC` and
  created again loses its source edge on 25.5 under load (#86413, Highlight's migrations
  in the corpus): every `DROP` of ModHouse is synchronous
  (`database_atomic_wait_for_drop_and_detach_synchronously = 1`). Which secrets
  `SHOW CREATE` hides grows with the releases (26.10: the password of a URL): a literal
  with `[HIDDEN]` matches with each `[HIDDEN]` as any text. 25.5–25.8 print the implicit
  `auto_minmax_index_*` indexes after an `ALTER`, which a `CREATE` refuses: they are
  dropped from what ModHouse reads. A `DROP` with `check_referential_table_dependencies`
  refuses an object a view, an MV or a dictionary depends on: `schema refresh` drops its
  scratch objects in the reverse of the lock order to prove that order.

## Architecture

```text
cmd/modhouse/            main.go: cli.Execute(ctx, os.Args[1:])

internal/
  cli/                  the root cobra command, all commands, the document of the
                        outcome (OUTPUT.md), exit codes
  errcode/              the codes of errors and their registry (finding or error)
  config/               modhouse.yaml loading, env expansion, conversion to engine options,
                        the scratch databases of the project (ScratchDatabases)
  engine/               Engine, New, options; Lint, Plan, Install, Adopt, Rollback,
                        Verify, Status, Dump, schema refresh, the proof of the order
  modtest/              the tests of the modules (`modhouse test`): smoke, contracts,
                        scenarios, module dependencies (Suite.Execute → Report)
  check/                `modhouse check`: Project (lint, consistency, install, tests in
                        order) and Consistency on two fs.FS with scratch databases
  project/              domain model: Project, Module, File, Migration, Lock, Effect
  loader/               fs.FS → project model
  publish/              the generated files of a module → its directory, all or none
  graph/                topological sort, cycle detection
  rules/                built-in rules
  kind/                 the kinds of objects (table, view, mv, rmv, dict, other)
  envsub/               placeholders, substitution, escaping
  sqlfile/              lexer, statements, substitution, normalisation, object names,
                        the history of objects through the scripts an install ran (refresh)
  state/                state store (versions, adopt seeding, lock)
  runner/               executes the statements of a file, records migration events
  ddl/                  ClickHouse catalog introspection (system.tables: objects,
                        dependencies, replicas), SHOW CREATE collection, canonical DDL
                        (formatQuerySingleLine + token normalisation), dump transforms on
                        tokens, the placeholders of a lock entry from its definition
  server/               facts of the server on connect, preflight, hints of error codes
  chsql/                error codes of ClickHouse, scanning a column into a set
  testenv/              scratch databases: naming, creation, cleanup with timeout; used by
                        consistency, verify --ddl, schema refresh, scenarios and the e2e
  gitref/               git ref → fs.FS (CLI only)
  chtest/               helpers of the integration tests (a database per test)
  ci/                   command (go run ./internal/ci) of the library CI: ClickHouse in
                        Docker per release and topology, the suites of go test against it,
                        the matrix of releases for the workflows and ci-local; not in the
                        binary
  scaffold/             templates for `modhouse init` (embedded from examples/standalone) (v0.2)

examples/
  shop/                 demo project for a cluster: modules, modhouse.yaml, compose.yml with
                        a cluster of one (embedded Keeper)
  standalone/           consumer repo without Go: GitLab CI + GitHub Actions, docker-compose (v0.2)
testdata/shop/          the module shop of the integration and e2e tests (every dump kind,
                        tests/); its SQL has the placeholders of chtest.Env.SQL
e2e/                    CLI e2e (build tag e2e): testscript scripts in testdata/*.txtar in
                        single and cluster topology, the faults of the contract
examples/*_e2e_test.go  the examples run by the binary as they are (build tag e2e): shop
                        unchanged on a cluster, the walkthrough of starter
architecture_test.go    the import rules below
docs/
```

The packages are flat under `internal/`, as in the Go toolchain (`cmd/go/internal/…`):
a package is named for what it provides, not nested inside its caller or a directory of
its layer (most have several callers, and a directory per layer is a category, not a
package); who may import whom is the list of layers of
[Dependency boundaries](#dependency-boundaries), checked by a test, not the tree
(decided 2026-11-16).

- Unit tests next to code; ClickHouse integration tests next to code under build tag
  `integration`; e2e of the CLI in `e2e/`, of the examples in `examples/`.
- The internal state store interface allows unit-testing orchestration without a DB.
- The library is git-agnostic: consistency compares two `fs.FS`; the CLI resolves git
  refs.

### Dependency boundaries

Checks are of two kinds, and the boundaries follow them:

- **Static** (`internal/rules`, run by `lint`): work on the project model
  (`internal/project`: modules, files; SQL parsed by `sqlfile`) only; no database, no
  migrator, not even the loader — the model is owned by `project`, not by whoever reads
  it from disk.
- **Database-level** (`modtest`: smoke, contracts, scenarios, module dependencies;
  `check`: consistency; `verify`): read the **live ClickHouse catalog** through
  `internal/ddl` — e.g. module dependencies are the object graph of the installed
  database (a scan of the DDL the server prints; TESTS_FORMAT.md), not of the project's
  SQL files — and compare it with the project model
  (`Engine.Inventory`, no database needed). They need no state tables, so they work on
  a schema created by any migrator.

Layers (checked by `architecture_test.go`, which parses the imports of every non-test
file of the module). A package imports the packages of the layers listed for its own,
inside its layer only along the edges listed, a database driver only where marked; every
package belongs to a layer, so a new one fails the test until it is placed. Two stacks
meet in the engine: the project, read from files, and the server, read and written
through a connection; neither knows the other.

The imports that reach outside the process or own the command line are pinned to their
packages by the same test: `os/exec` to `gitref` and the CI command (the engine knows no
git), `net/http` to `modtest` (the scenarios) and the CI command, `cobra` to `cli`,
`os/signal` to `cmd/modhouse` and the CI command.

An arrow is "imports"; an import that follows from others is not drawn.

<!-- layers: generated by architecture_test.go, go test -update . -->
```mermaid
flowchart BT
  errors["errors: errcode"]
  kind["kind"]
  text["text: envsub, sqlfile"]
  project["project: project, graph"]
  loader["loader"]
  publish["publish"]
  rules["rules"]
  driver["driver: chsql"]
  catalog["catalog: server, ddl"]
  store["store: state, runner"]
  scratch["scratch: testenv"]
  engine["engine"]
  checks["checks: modtest, check"]
  config["config"]
  git["git: gitref"]
  cli["cli"]
  cmd["cmd: cmd/modhouse"]
  testing["testing: chtest, e2e, examples"]
  ci["ci"]
  text --> errors
  text --> kind
  project --> errors
  project --> kind
  loader --> text
  loader --> project
  publish --> project
  rules --> text
  rules --> project
  catalog --> text
  catalog --> driver
  store --> text
  store --> driver
  scratch --> text
  engine --> loader
  engine --> publish
  engine --> rules
  engine --> catalog
  engine --> store
  checks --> engine
  config --> engine
  config --> scratch
  git --> errors
  cli --> checks
  cli --> config
  cli --> git
  cmd --> cli
  testing --> scratch
```
<!-- /layers -->

| Layer | Packages | Imports | Driver |
|---|---|---|---|
| kind | `kind` | — | |
| text | `envsub`, `sqlfile` (→ `envsub`) | kind | |
| project | `project`, `graph` (→ `project`) | kind | |
| loader | `loader` | text, project | |
| publish | `publish` | project | |
| rules | `rules` | kind, text, project — the model, not the files | |
| driver | `chsql` (error codes, scanning a column into a set) | — | yes |
| catalog | `server` (facts on connect, preflight), `ddl` (catalog, probes, canonical DDL) | kind, text, driver — no project: the model of the server is apart from the lock format | yes |
| store | `state`, `runner` (→ `state`) | text, driver | yes |
| scratch | `testenv` (it does not check `test_environment`; `config.ScratchDatabases` does) | text | yes |
| engine | `engine` | kind, text, project, loader, publish, rules, driver, catalog, store — git-agnostic, scratch databases given by the caller | yes |
| checks | `modtest`, `check` (→ `modtest`) | kind, text, project, driver, catalog, engine — never store: they work on a schema created by any migrator | yes |
| config | `config` (modhouse.yaml → options) | kind, text, project, rules, engine, scratch | yes |
| git | `gitref` | — | |
| cli | `cli` | everything of the binary | yes |
| cmd | `cmd/modhouse` | cli | |
| testing | `chtest`, `e2e` (not in the binary) | text, scratch | yes |
| ci | `ci` (the command of the library CI: drives `go test` and `docker compose`) | — | |

No shared `Executor` / `Provisioner` abstraction is introduced for internal composition;
interfaces are defined next to their consumer and kept minimal.

### Public API

None yet (decided 2026-11-14): ModHouse is used as a binary, and an API published before
its users is an API frozen before it is understood. Moving a package out of `internal/`
later breaks no one; hiding a published one does. When a use needs Go, a thin public
package in front of `internal/engine` (own types, the engine behind them) is opened, in
this order:

1. **Embedding**: `New(db, fsys, opts...)`, `Plan`, `Install`, `Status` — a service
   applying migrations from `embed.FS` at start.
2. **Reports**: the JSON outputs of the CLI are the contract first; Go types of them
   follow it.
3. **Rules**: only if the rules of configuration (ROADMAP, "Own rules") do not cover a
   need; a read-only view of modules, files and statements, not the internal model.

What a project adds today is configuration:

| Need | How | Release |
|---|---|---|
| Own tags, rules allowed per object with a reason, replica placement | folders of `schema/` (tags, layers) and `objects` in `module.yaml` (order is never configured) | v0.1 |
| Naming conventions | `naming` in config | v0.1 |
| Preconditions for adopt | `adopt.preconditions` (SQL) in config | v0.1 |
| Own rules | a query over the catalog of the scratch install, a forbidden pattern of the SQL (ROADMAP, "Own rules") | v0.2 |
| Notifications, metrics, audit | the JSON output of the commands (`--format json`), the journal of the state tables | v0.1 |

### Check zones

The checks split by who runs them and why (decided 2026-11-08, H12):

| Zone | Who runs it | What it checks | Commands |
|---|---|---|---|
| **1. Library CI** | this repository | ModHouse against ClickHouse across many schemas: unit, integration, fault, cross-version, the server-config matrix, mutation tests, the corpus | `go run ./internal/ci` (`make ci-library`; jobs `library: …`) |
| **2. Project CI** | every pull request of a project | its migrations and data model | `modhouse check --base-ref REF` |
| **3. Before a deploy, on production** | the deploy of a project | read-only: what will change, what is there | `plan` / `plan --adopt`, `test --no-scenarios`, `verify` |

**The rule of the boundary:** a check that depends on the user's schema belongs to zone
2 or 3; a check of ModHouse against the server across schemas belongs to zone 1. Zone 1
never needs a user's schema; zones 2 and 3 never test ModHouse itself.

**`modhouse check`** runs zone 2 in one command, in order: `lint --base-ref`, `check
consistency` (the proof `schema refresh` ends with: CI does not rely on the author
having run it), a fresh install of HEAD into a scratch database as production installs
(plan, state tables, lock, verify; the database variable pointing at the scratch
database), the tests of the modules there (smoke, contracts, scenarios, layer
dependencies). The tests run on a proven schema only, so that a failure names its real
cause. A step runs only when the steps before it passed (the later ones are reported as not
run); one report with a section per step, one exit code (an error of a step: 1, a
failed step: 2). An error of the server is explained by its code (`server.Explain`:
344 a feature gate, 115 a setting of a newer release, 452 / 472 constraints, 225 no
Keeper, 489 a dictionary, 717 an experimental feature, 56 / 336 an engine the release
lacks), also for every other command; the settings of the session that differ from
their defaults and are not of tier Production are listed with the install, the
features the schema took from the profile of the test server. The subcommands stay
for a pipeline that wants its own steps. `clickhouse-local` as a pre-step without a
server was considered (SERVER_FACTS, "What the source says about releases and tests")
and not taken: it covers MergeTree, views, Kafka tables and `CLICKHOUSE` dictionaries,
not `Replicated*` engines nor `ON CLUSTER`, and zone 2 needs a server for the install
and the tests anyway.

**The bridge:** the library CI runs zone 2 exactly as a user does — `modhouse check` on
`examples/shop` (`make ci-project`, job `project: examples`: the binary with the
example's `modhouse.yaml` on the cluster of one, then the e2e test of the example on the
two-replica cluster of the matrix) and on `examples/starter` (one server; its e2e test
runs the walkthrough of its README as it is); every check of
zones 2 and 3 is exercised there. Run zone 2 on the ClickHouse release of production,
and on the target release before an upgrade: newer releases refuse some `CREATE`s older
ones accepted (SERVER_FACTS, "What the source says about releases and tests"; the
corpus met it: umami on 26.8).

Results in the consuming repository: the JSON document is the one machine format; a
pipeline turns its `messages` into GitLab Code Quality or GitHub annotations with `jq`
(TESTING.md, "Findings in the merge request"). Formats of their own (JUnit, Code
Quality, GitHub) and a markdown plan are v0.2 (ROADMAP, M5). ModHouse needs no CI tokens. Cluster-topology projects use a
"cluster of one" ClickHouse with macros and embedded Keeper in CI; `modhouse init` and
the examples ship this config.
