# CLI (`modhouse`)

Status: specification. Each command is marked with the release that introduces it.

| Release | Commands / features |
|---|---|
| v0.1 | `lint` (incl. `--base-ref` / `migration_order`), `plan`, `install` (auto-adopt, auto-verify, `--dry-run`, `--skip-tag`, module lists from env, `--allow-out-of-order`), lock (on by default, `--no-lock`), `adopt` (+ preconditions), `rollback`, `reapply`, `verify` (missing objects, replicas), `status`, `test` (smoke, contracts, scenarios, module dependencies), `check consistency`, `schema dump`, `diff`, `schema refresh`, `version`; formats `text`, `json` |
| v0.2 | drift gate (`--allow-drift`), `verify` extra objects and `--ddl`, `test` `--junit` / `--affected`, `affected`, `--module-set`, `init`, `doctor`, formats `markdown` (plan), `gitlab-codequality`, `github` (lint); library hooks and executor middleware |

---

## Global flags

| Flag | Env | Meaning |
|---|---|---|
| `--config PATH` | `MODHOUSE_CONFIG` | config file (default `./modhouse.yaml`) |
| `--dsn DSN` | `MODHOUSE_DSN` | overrides `connection` |
| `--format F` | `MODHOUSE_FORMAT` | `text` \| `json`, for every command; default `text`; anything else is a usage error (exit 1), printed as text |
| `--report json=PATH` | | also write the JSON document ("Output") to PATH, with either format and on a failure too (repeatable) |
| `--log-level L` | `MODHOUSE_LOG_LEVEL` | `debug` \| `info` \| `warning` \| `error` (`warn` is `warning`; any case); default `info`; anything else, `info+2` included, is a usage error. The log names the levels the same way |
| `--log-format F` | `MODHOUSE_LOG_FORMAT` | `text` \| `json`; default `text`. With `json` every line of stderr is a JSON record, the final error (`code`, `hint` when known) and the project errors before it included |

Precedence: flags > `MODHOUSE_*` env > file > defaults (CONFIG.md).

Logs go to stderr; command results to stdout ("Output"). At `info` level the tool prints progress
lines per module, schema object, migration and the tail with the outcome
(`applied`, `skipped`, `recorded`). `debug` adds every executed statement.

Connection: `connection.dial_timeout` (CONFIG.md, default 5s) bounds connect + ping;
failure → exit 1. There is no statement timeout by default; ClickHouse settings such as
`max_execution_time` can be set in `connection.settings`.

## Output

Three channels: stdout holds the result only, stderr the logs and diagnostics, the exit
code the outcome. With `--format text` stdout is the text of the result; the final error
goes to stderr as `error: …`; for a statement the server refused or that lost its answer,
`run: <run_id>` (its statements carry it in their `log_comment`, STATE_TABLES.md, read back
as in MIGRATION_PLAYBOOK.md, "If a deploy fails"); for an error of the server with a known
code, `hint: …`. With `--log-format json` the record of the error has `run` instead.

With `--format json` stdout holds exactly one JSON document for every outcome of every
command: success, findings, an error, an error of usage (an unknown command or flag, a
missing value, a bad `--log-level`, wherever `--format json` stands among the arguments).
The final error is in the document and on stderr. Help (`--help`, `help`, a command group
without a command) and shell completion print text of their own.

```json
{
  "format_version": 1,
  "command": "check consistency",
  "ok": false,
  "run_id": "3f9a0c1b2d4e",
  "result": {},
  "error": {"code": "sql_failed", "message": "…", "clickhouse_code": 60, "file": "…", "line": 3},
  "messages": [],
  "steps": []
}
```

- `format_version`: incremented by a change that is not an addition. Every path of the
  document of every command and its JSON type is listed in
  `internal/cli/testdata/document.golden`.
- `command`: the command path without `modhouse`; empty when no command was found.
- `ok`: the exit code is 0.
- `run_id`: 12 hex digits, one per run; the last part of the owner of the lock
  (`host:pid:run_id`, STATE_TABLES.md).
- `result`: the report of the command, `null` when it stopped before one; the JSON of each
  command below is this field.
- `error`: `null` on success, else the error that stopped the run: `code` ("Error
  codes"), `message` (its text, the values of variables hidden), `hint` for an exception
  of the server with a known code, `clickhouse_code` of that exception, and where known
  `module`, `version`, `file`, `statement` (index from 1) and `line` (empty fields
  omitted). A `file`, here and in `messages`, is relative to `modules_dir`.
- `messages`: every finding and warning of the run, each `{level, code, message}` with,
  where known, `module`, `object`, `file`, `line` and other attributes in `attrs`, in this
  order: the warnings of the run ("Warning codes"; listed whatever `--log-level`, which
  filters stderr only; the same warning twice once), the findings of `result` (a
  violation: the level and name of its rule; a note of `lint`: `info`, `note`; a failed
  test: `tests_failed`, a warning of `module_dependencies`; a problem of `check
  consistency`: `inconsistent`, a warning of `public_contract` or `down_roundtrip`;
  `verify_failed`; `databases_differ`; an applied version without a file of `plan`,
  `install` and `status`: `applied_newer_than_files`, `applied_file_missing`, both
  `warning`; the reports of the steps of `check`), then
  the project errors the final error carries and the final error itself, the last
  message. A fact is in `result` or in the log, never in both: `messages` is its one flat
  list, for the reports that annotate files.
- `steps`: the journal events the run recorded or tried to record, in order, kept on a
  failure: `{module, version, file, action, outcome, error, duration_ms}`; `action` as
  in the journal (STATE_TABLES.md), `outcome` `applied`, `failed` or `unknown` (the
  answer of the server was lost: the statement may have run). Not the events of scratch
  databases (`check`, `test`, `schema refresh`); empty for a read-only command and
  `--dry-run`.

### Error codes

The `code` of an error is stable: a program tells the causes apart by it alone, never by
the text. The exit code follows from it: a finding exits 2, any other code 1. One code is
one thing a program does about it; the message says the rest. When an error has several
causes the outermost code wins: a statement cut by a lost lock is `outcome_unknown`, the
lock lost is in the message. `modhouse check` fails with the error of the step that did
not pass, so its code names the cause as for any command.

| Code | Exit | Cause |
|---|---|---|
| `usage` | 1 | fix the invocation: a command, a flag, an argument, `--module` naming no module |
| `config_invalid` | 1 | fix the environment: modhouse.yaml, the variables, `test_environment`, a setting modhouse fixes; on connecting, credentials, the database or the access the server refuses (codes 516, 81, 497) |
| `git_ref_unknown` | 1 | `--base-ref` names no ref: in CI, fetch the base branch |
| `project_invalid` | 1 | fix the project: a file modhouse cannot read |
| `project_errors` | 2 | project errors stop a change of the database: nothing was changed |
| `database_unavailable` | 1 | wait and run again: no connection, or it broke outside a statement, or the server could not reach another server or Keeper outside a statement (`clickhouse_code` 279, 999) |
| `lock_conflict` | 1 | wait: another run holds the lock after `lock.timeout` |
| `lock_lost` | 1 | another run took the lock over |
| `ddl_pending` | 1 | wait: unfinished distributed DDL of the database after `lock.timeout` |
| `interrupted` | 1 | canceled by a signal or a deadline outside a statement |
| `outcome_unknown` | 1 | find out first: the answer to a statement was lost (a broken connection, a cancel, a lost lock), the server keeps running it (`TIMEOUT_EXCEEDED`), it was killed (394), lost Keeper (999) or another server (279), or it ran and the journal did not take its event; it may have run (STATE_TABLES.md, "Unknown outcome") |
| `failed_meanwhile` | 1 | find out first: another run failed on a migration of this run while it waited for the lock; nothing was run (STATE_TABLES.md, "Failed meanwhile") |
| `server_setup` | 1 | the server or the cluster lacks what modhouse needs (Keeper, macros, access, logs, a release) |
| `sql_failed` | 1 | the server refused a statement (`clickhouse_code`) |
| `unmanaged_schema` | 2 | no state tables but objects of schema/ exist: take the database over with `adopt` |
| `migration_order` | 2 | a pending migration older than the latest applied one |
| `migration_edited` | 2 | an applied migration was edited |
| `migration_unchanged` | 2 | `reapply` of a migration whose statements did not change |
| `schema_differs` | 2 | live objects differ from schema.lock |
| `adopt_refused` | 2 | `adopt` cannot run: a precondition, missing objects, the history of the previous migrator, a module installed or without schema/ |
| `rollback_refused` | 1 | `rollback` or `reapply` cannot run: not allowed here (`allow_rollback`), no state tables, nothing applied, the version to reapply not applied, no file or content of it |
| `no_down` | 2 | an applied version to roll back has no Down |
| `target_refused` | 1 | `install --to` cannot reach the target: a fresh database, a selected module not installed, the module of the target past it |
| `graph_invalid` | 2 | the object graph cannot order a fresh install |
| `refresh_refused` | 2 | `schema refresh` cannot write the schema the history gives, or the base ref is no base for HEAD |
| `lint_failed` | 2 | the verdict of `lint` |
| `verify_failed` | 2 | the verdict of `verify` (also the verification after `install` and `adopt`) |
| `tests_failed` | 2 | the verdict of `test` |
| `inconsistent` | 2 | the verdict of `check consistency` |
| `databases_differ` | 2 | the verdict of `diff` |
| `unexpected` | 1 | not classified: a cause from outside modhouse (files, git) or a defect of modhouse |

### Warning codes

A warning of the run is logged with its code (`code=` in the log), or is a fact of the
result; both are listed in `messages`. It never changes the exit code.

| Code | Warning |
|---|---|
| `server_untested` | the release of ClickHouse is not one modhouse is tested on |
| `lock_other_major` | schema.lock was written by another major version: its graph was proven there |
| `lock_taken_over` | the stale lock of another run was taken over |
| `lock_heartbeat_failed` | the heartbeat of the lock failed once |
| `lock_release_failed` | the lock was not released within 10 s (the server or Keeper out of reach): the next run takes it over after `lock.ttl` (MIGRATION_PLAYBOOK.md, "A lock left behind") |
| `scratch_left_over` | scratch databases of a run that was killed |
| `graph_workaround` | a reference of the object graph the order works around |
| `reference_unconfirmed` | a reference the server does not confirm |
| `probe_insert_failed` | the graph probe cannot insert into a table: not probed |
| `probe_no_views_log` | the server keeps no `system.query_views_log` |
| `probe_refresh_unfinished` | the first refresh of a view did not finish: not proven |
| `replica_inactive` | an inactive replica of a `Replicated` database: the run does not wait for it, it applies the log of the database when it is back |
| `engine_not_replicated` | the SQL of the run creates tables of an engine that does not replicate in a `Replicated` database: each replica keeps its own data |
| `applied_newer_than_files` | an applied version without a file, newer than every file (a result of `plan`, `install`, `status`) |
| `applied_file_missing` | an applied version without a file, missing from the history (a result of `plan`, `install`, `status`) |
| `partly_verified` | `install --to` left migrations pending: the verification did not check that every object exists (a result of `install`) |

`--report json=PATH` writes the same document to a file: a readable text log and a
machine artifact from one run. A report that cannot be written is an error of the run.

## Module selection flags

Used by `plan`, `install`, `adopt`, `verify`, `status`, `test`, `check consistency`, `lint`:

| Flag | Meaning |
|---|---|
| `--module a,b` | these modules; empty items are ignored, so a list can be built from env, e.g. `--module core,reports,$EXTRA_MODULES` |
| `--module-set NAME` | modules of `module_sets.NAME` (v0.2) |
| (none) | all modules |

Dependencies of the selected modules are always included. `--module` and `--module-set`
are mutually exclusive. `rollback` takes `--module` too, with the modules that depend
on the selected ones instead of their dependencies ([rollback](#rollback--v01)).

`--skip-tag T` (repeatable): skip the schema objects tagged `T` (`external`: the tables
of streaming engines; any other tag: a folder of the schema file, MODULE_FORMAT.md) and
every object
that references a skipped one, in `plan`, `install`, `adopt`, `verify`, `test`, `check
consistency`. It affects **schema objects only** (bootstrap, verify, smoke); migrations
always run.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | error: bad config, connection failure, SQL execution failure, internal error |
| 2 | findings: project errors and rules of level `error`, test failures, `verify` differences, consistency differences, drift-gate refusal (v0.2), failed adopt precondition |

---

## lint — v0.1

Static checks without a database.

```
modhouse lint [--module ...] [--base-ref REF] [--format text|json]
```

- `--base-ref REF`: also runs rule `migration_order` against REF (migrations added since
  REF must be newer than every migration of the same module at REF). A REF without
  modules (the change that adds the first ones) is an empty project: every module is
  new.

- Runs the project errors and the rules whose level is not `disabled` (MODULE_FORMAT.md,
  CONFIG.md "Rules"). A violation of level `warning` is printed with `warning:` before
  its message and does not fail: exit 2 only for an `error`. The last line counts both:
  `1 error(s), 2 warning(s) in 3 module(s)`. In JSON every violation has `level`
  (`error` or `warning`).
- With `--module`, checks the selected modules and their dependencies only.
- Deterministic: modules in install order (name as tie-breaker), all violations
  collected, output sorted by file and line.
- Formats `gitlab-codequality` and `github` are v0.2:
- `gitlab-codequality`: JSON array for `artifacts:reports:codequality`
  (`description`, `check_name` = rule, `fingerprint`, `severity`, `location.path`,
  `location.lines.begin`).
- `github`: workflow commands `::error file=<path>,line=<n>,title=<rule>::<message>`.

## plan — v0.1

What `install` (or `adopt`) would do. Read-only; never locks.

```
modhouse plan [selection] [--skip-tag T] [--to VERSION | --adopt] [--explain] [--format text|json]
```

`--to VERSION` plans `install --to VERSION`, with its refusals.

Output: cluster mode (fresh / managed), module order, per module: install state, the
number of schema objects before the tail (bootstrap; skipped ones counted), pending
migrations, each with the statements of its Up that destroy data (`destructive, line N:
DROP TABLE t drops its data`; JSON `destructive: [{line, what}]`; rule
`destructive_change`, which `install` does not apply); then the tail and its objects (MODULE_FORMAT.md, "Order of a fresh
install"); with
`--adopt`: the rows that would be recorded. Applied versions of an installed module
without a file are a warning of `plan`, `install` and `status`, never a refusal (rolling
an application back to its previous release must stay possible), named apart: newer
than every file of the module (`applied_newer_than_files`: an older release over a newer
database) or missing from the middle of its history (`applied_file_missing`: a lost
file); text `<module>: warning: applied <version> (<file>) has no file …`, JSON
`applied_without_file: [{version, file, newer_than_files}]` per module, and in
`messages`. Adopt preconditions are evaluated: a failed
one is an error (exit 2), passed ones are logged. `--explain`: for every module the plan
bootstraps, every object of its `schema.lock` with its order class and why (e.g.
`initiator, fires on kafka_orders (streaming engine Kafka)`, `passive, engine
ReplicatedMergeTree is passive`) and its references (`after`); the class is computed
from the locks of the project with the `graph` config (CONFIG.md), and a class that
differs from the lock says so (run `schema refresh`); and its position — `<n>` in its
module, `tail <n>` or `skipped` — with the reason (`passive: before the triggers of the
module`, `trigger: …`, `initiator: flows start after every module is built`,
`references <objects> of the tail`, `tag external`, `references skipped <object>`). v0.2:
the drift-gate result and format `markdown`.

`markdown` (v0.2) is meant for an MR/PR comment; posting it is done by the pipeline.
Risk annotations per statement are v0.2+ (future ideas).

## install — v0.1

```
modhouse install [selection] [--skip-tag T] [--to VERSION] [--dry-run [--show-values]] [--no-verify] [--allow-out-of-order] [--no-lock] [--format text|json]
```

1. The project errors (CONFIG.md, "Rules") of the selected modules; one → exit 2 before
   any change. The rules do not run: they never stop a deploy. `plan`, `adopt` and
   `reapply` check the same.
2. Variables of the selected modules are checked against `vars`.
3. Mode detection. No state tables but `schema/` objects exist:
   - with `adopt.auto: true` (CONFIG.md) → **auto-adopt**: preconditions, then as
     `adopt`, then continue with step 6 (v0.1; lets a deploy via container entrypoint
     take over a database without a manual step);
   - otherwise unmanaged-schema guard → exit 2, suggests `adopt`.
4. **Drift gate** (v0.2, managed mode): compare the database with the schema fingerprint
   recorded after the last successful modhouse operation (STATE_TABLES.md); differences →
   refuse with exit 2, unless `--allow-drift`.
5. **Preflight** (v0.1), when the plan is not empty and not `--dry-run`, before the
   lock and anything else is applied; every problem is listed, exit 1:
   - ClickHouse Cloud (`cloud_mode = 1`) is refused, and so are a database with engine
     `Replicated` outside `topology.mode: replicated` and that mode on a database of
     another engine;
   - in replicated mode (CONFIG.md, "Replicated mode"): a refreshable view without
     `APPEND` in a database of more than one shard (`system.clusters`, the cluster named
     after the database), a refreshable view when Keeper lacks the feature flag
     `create_if_not_exists` (`system.zookeeper_connection.enabled_feature_flags`), a
     `Replicated*MergeTree` with Keeper arguments while
     `database_replicated_allow_replicated_engine_arguments` is 0 (unless
     `connection.settings` set it); tables of an engine that does not replicate
     (`system.table_engines`: a sorting key, no replication) are the warning
     `engine_not_replicated`; a read of every replica skips an unreachable one;
   - every macro the run needs exists on every replica (`clusterAllReplicas(<cluster>,
     system.macros)`; on the server in single topology): macros in string arguments of
     `ENGINE = …(…)` and in `ON CLUSTER` of the statements to run, and in the state
     engine; `{database}`, `{table}`, `{uuid}` are filled in by the server;
   - when a `CREATE` to run has a `Replicated*MergeTree` without its Keeper path and
     replica name, `default_replica_path` and `default_replica_name` are equal on every
     replica (`clusterAllReplicas(<cluster>, system.server_settings)`), and their macros
     are checked as above;
   - grants, with `CHECK GRANT` (skipped on a server without it): `CREATE TABLE`,
     `SELECT`, `INSERT` on the state tables, `CREATE TABLE`, `SELECT`, `INSERT`,
     `ALTER UPDATE`, `ALTER DELETE` on the lock table (when locking), and per statement
     to run `CREATE TABLE | VIEW | DICTIONARY`, `DROP …` and `INSERT` on its object.
     `ALTER` is not checked (its privileges are per action);
   - objects of other databases referenced by the modules to bootstrap
     (`schema.lock`, `after: {db.name: …}`) exist.

   Before that, every operation with a database reads the facts of the server once:
   version (a server older than the oldest supported release, 25.5, is refused with
   exit 1; a release outside the tested matrix is logged as a warning), database engine, the settings it knows, `cloud_mode`; in cluster topology
   also `system.macros` (to expand macros in `topology.cluster`, anywhere in the name)
   and `system.clusters`: a cluster that does not exist fails with exit 1. A module
   whose `schema.lock` was written by another major version of ClickHouse is logged as
   a warning. A user
   without access to those tables gets the error with the grants to add. `rollback`
   and `reapply` run the same preflight on the statements they execute.
6. **Before any change**, every object that already exists in a module to bootstrap
   (one with schema files, on a managed database) is compared with its `schema.lock`
   entry, as `adopt` does: a difference → exit 2 with the diff, because the bootstrap
   records the migrations without running them. When the journal holds an installed
   module that has no files, the error names it as a likely rename. A fresh database has
   nothing to compare; what an interrupted bootstrap created matches the lock; a module
   removed on purpose stops nothing.

   Per module in order: bootstrap (not installed): its passive objects and triggers in
   the order of `schema.lock` (by levels of the graph, `install.parallel` at a time:
   DESIGN.md, "Order"), its migrations recorded; or apply pending migrations
   (installed). Then **the tail** of the run: the initiators of the bootstrapped modules
   and what references them; then the bootstrapped modules are
   recorded installed (MODULE_FORMAT.md, "Order of a fresh install"). A run that fails
   before leaves them not installed, and a re-run completes them. A pending migration older than the
   latest applied one of the same module → exit 2, unless `--allow-out-of-order`
   (dev databases only). An applied migration whose statements changed → exit 2 (fix
   with `reapply` where rollback is allowed, otherwise with a new migration); a cosmetic
   edit (comments, whitespace, the markers) is not a change.
7. **Auto-verify** after applying, unless `--no-verify`: also after a run that had
   nothing to apply (it is one catalog query and catches objects dropped by hand);
   a failure is exit 2 after the plan was applied. In cluster topology it reads
   `clusterAllReplicas(<cluster>, system.tables)`, so the user needs the privileges for
   that table function and every replica must be reachable.

- `--to VERSION`: the pending migrations of the selected modules (dependencies included)
  with a version up to and including VERSION, in the usual order; the later ones stay
  pending and are not out of order (staged rollouts from one release, bisecting a
  failure, rehearsals of a takeover). Versions are timestamps unique in the project, so
  this is the history of every module as of VERSION; `--module` narrows it. It only goes
  forward: on a stand, `rollback --to` goes back. Refused before any change:
  - VERSION is no migration of a selected module (`usage`);
  - `target_refused`: the database is not managed (a first install, and an adopt,
    install the last version of the schema), a selected module is not installed (the
    error names the installed ones for `--module`), or VERSION and a newer version of
    its module are applied (the database is past the target).

  A target already reached is a no-op. When migrations after VERSION stay pending, the
  verification checks where the present objects are but not that every object exists
  (those migrations may create the missing ones; where an object should be is taken
  from its schema file, as written for the last version: docs/research/GUESSES.md); the
  result says so (`partly_verified`, JSON `partly_verified: true`). The plan has `to`
  and, per module, `after_target`: the pending migrations left; the text says `after
  VERSION: <n> migration(s) stay pending`.
- `--dry-run`: print the statements that would be executed; nothing is executed or
  recorded. The values of variables are printed as their placeholders
  (MODULE_FORMAT.md, "SQL file processing"); `--show-values` prints the values. The same
  holds for `rollback` and `reapply`.
- Lock (v0.1; `lock.enabled`, default `true`: KeeperMap on a cluster, generations of a
  table on a single server; `--no-lock` skips it for one run): protocol in
  STATE_TABLES.md. A run that waited for the lock
  re-plans and exits 0 when nothing is left.

The drift gate (v0.2) refuses by default; `--allow-drift` (v0.2) overrides it.

## adopt — v0.1

Take over a database whose schema matches `schema/`.

```
modhouse adopt [selection] [--skip-tag T] [--no-verify] [--no-lock] [--format text|json]
```

1. Refuse if a selected module is already installed (`adopt_refused`, exit 2).
2. Preconditions: each `adopt.preconditions[].query` must return true; failure → exit 2
   with the precondition name. Then `BeforeAdopt` hooks (library, v0.2).
3. Every object from `schema/` of the selected modules must exist (missing → exit 2 with
   the list) **and match `schema.lock`** of its module (canonical DDL, MODULE_FORMAT.md;
   mismatch → exit 2 with a diff per object). Modules without `schema/` cannot be adopted (nothing to compare
   with) → `adopt_refused`, exit 2. An empty module (no schema or migrations) is adopted
   along: it has nothing to compare and needs no `schema.lock`.
4. Create state tables; write `adopt` events for all migration versions, then version 0
   last.
5. Schema objects are not touched. Auto-verify unless `--no-verify`.

`modhouse plan --adopt` shows the same without changes. `install` performs the same steps
automatically when `adopt.auto: true`.

**From a previous migrator** (`adopt.previous`, CONFIG.md): the database may be at any
migration of that migrator, not only at the head of `schema/`. The query returns the
names it applied; a migration whose aliases (MODULE_FORMAT.md, "Aliases") are all among
them is *done* (some of the aliases of a squash but not all: exit 2 before any change).

- Before any change (exit 2, nothing created): every name the query returns is the alias
  of a migration of the project (of any module, selected or not), otherwise a migration
  of the previous migrator would be lost; and in each module the done migrations come
  first in version order (a done one after one that is not is a gap the previous
  migrator left).
- A module whose migrations are all done is checked as in step 3 before any change.
- In a module with migrations left, step 3 is skipped; the done ones are recorded
  (`adopt` with `alias`), the others executed (`executed`) in order, then every object
  of the module must exist and match `schema.lock`; version 0 is recorded only then. On
  a difference (exit 2 with the diff) the module stays not installed and its events stay
  recorded: the next run executes nothing again and compares again.
- An adopt that stopped half-way is completed by the next `install` (the module has
  `adopt` events but no version 0): the migrations recorded are kept, the rest as above.
  In a managed database that was adopted, a module not installed whose migrations the
  previous migrator applied (one not selected at the time) is adopted the same way
  (with `adopt.auto`; otherwise exit 2, suggests `adopt --module`), never bootstrapped.
- After that the previous migrator must not run on the database again: what modhouse
  executes it does not see.

## rollback — v0.1

```
modhouse rollback [--to VERSION] [--module a,b] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

- With `--to VERSION`: rolls back **every applied version newer than VERSION**, newest
  first; VERSION stays applied, as with `goose down-to` and `install --to`. Versions are
  timestamps unique in the project, so this is the history of every module as of
  VERSION. VERSION must be a migration of the selected modules, applied or with a file
  (`usage` otherwise); nothing newer applied is a no-op. It does not apply what is
  pending below VERSION: that is `install --to VERSION`.
- Without `--to`: rolls back the most recently applied migration (latest applying
  event; a bootstrap records its migrations at one time, the highest version among them
  is the latest), as `goose down`.
- Modules: every module of the journal; `--module a,b` selects these **and the modules
  that depend on them** (the reverse of `install`, which adds the dependencies): a
  dependent's newer migration may use what is rolled back.
- Runs the `Down` section of each migration **as applied** (`content` in
  `modhouse_versions`), writes a `rollback` event per version (STATE_TABLES.md). Rows are
  never deleted.
- A migration without a `Down` section (or a version recorded by `bootstrap` / `adopt`,
  whose content has no Down) stops the rollback before anything is executed: exit 2,
  lists the versions.
- After a rollback the versions are pending again; `install` re-applies them.
- Allowed only when `allow_rollback: true` (CONFIG.md), otherwise exit 1.
- An admin API whose "down" endpoint takes the version to revert passes the version
  applied before it ([MIGRATING.md](../guides/MIGRATING.md#from-another-migration-tool);
  `status --format json` lists the applied versions).

## reapply — v0.1

```
modhouse reapply VERSION [--module M] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

`Down` of VERSION as applied (`content`), then `Up` of the current file; writes a
`reapply` event with the new checksum and content. Only VERSION is affected (newer
versions stay applied — the author is responsible for compatibility). For fixing a
migration on a stand after merge. Allowed only when `allow_rollback: true`. A
migration whose statements did not change (only comments, whitespace or the markers;
MODULE_FORMAT.md, "Versioned migrations") is refused before any statement, exit 2: its
Down would run for nothing.

## verify — v0.1

```
modhouse verify [selection] [--skip-tag T] [--format text|json]
```

v0.1: missing objects and replica placement (all replicas; exactly one replica of the
cluster for RMVs and objects with `replicas: one` in `objects` of their module; one
replica of every shard with `replicas: one_per_shard`). v0.2: extra objects and `--ddl` comparison (TESTS_FORMAT.md); `--ddl`
needs permission to create a scratch database; outside `test_environment: true` (e.g. on
production) the scratch install skips objects tagged `external` so that no consumer connects to
brokers, and their objects are compared by existence only. Differences → exit 2.

## status — v0.1

```
modhouse status [selection] [--format text|json]
```

Per module: installed or not, applied versions with their latest event (`action`,
`event_at`, `applied_by`, `tool_version`, `run_id`), pending migrations with the last `failed` /
`unknown` / `rollback` event (the text names the run of a `failed` or `unknown` one),
applied migrations whose
file checksum changed, migrations recorded in the database but missing in files.
`--format json` is meant for tools, e.g. an admin API listing migrations. Read-only; works on a database without state tables (`mode: fresh`).

JSON: `{mode, modules: [{name, installed, applied: [{version, file, event: {action,
event_at, applied_by, tool_version, run_id, error}, edited, missing_file, newer_than_files}],
pending: [{version,
path, event}]}]}`. Version 0
(the bootstrap marker) is not listed in `applied`; `installed` reflects it.

## test — v0.1

```
modhouse test [selection] [--skip-tag T] [--no-scenarios] [--update] [--timeout D] [--format text|json]
modhouse test --affected --base-ref REF [...]          # v0.2, as --junit FILE
```

v0.1: smoke, contracts (by object and the queries of consumers), scenarios, module dependencies. v0.2: `--junit`, `--affected`. Runs against the connected database (modules must be installed).
`--timeout`: per module, default 10m. Smoke and contracts run for every selected module,
with or without scenarios. `test` reads no modhouse state: the schema may have been
installed by `modhouse install` or by any other means.

**Safety:** scenarios truncate module tables and load data. Unless
`test_environment: true` (CONFIG.md), `test` refuses before touching anything (exit 1)
when a selected module has scenarios; `--no-scenarios` runs only the read-only checks
(smoke, contracts, module dependencies) and is safe on any database, e.g. after a
production deploy. Scenarios run over `connection.http_url`; without it `test` refuses
the same way (`config_invalid`).

`--update` writes the result of each query of `expect/` without an `.error` into its
`.csv`, each run twice and an unstable result refused (TESTS_FORMAT.md, "modhouse test
--update"); text output lists `wrote <path>` for each file written.
Failures → exit 2. `--affected`: only
modules changed since `REF` plus their transitive dependants.

Output: text prints every failed case (`FAIL <module>/<case>` and the failure) and
every skipped case (`SKIP <module>/<case>` and the reason),
`<module>: N passed, M failed[, K skipped]` per module and a total; json is the report
`{"modules": [{"name", "cases": [{"name", "failure", "skipped"}]}], "updated": [path]}`
(`failure`, `skipped` and `updated` omitted when empty). Skipped cases do not fail the run. Bad test files, no connection and the scenario guard are errors
(exit 1); the report printed up to that point is kept.

## check — v0.1

```
modhouse check --base-ref REF [selection] [--skip-tag T] [--timeout D] [--format text|json]
```

The checks of a project's CI in one run (DESIGN.md, "Check zones", zone 2), in order:

1. `lint --base-ref REF`;
2. `check consistency --base-ref REF`: the proof of `schema/`, the comparison `schema
   refresh` ends with;
3. `install`: a fresh install of HEAD into a new scratch database, as `install` does on
   production (plan, state tables, lock, verify), with `dump.database_var` set to the
   scratch database;
4. `test` on that database, scenarios included (`--timeout` per module, default
   10m), with what the contracts read taken from `system.query_log`: a query of a
   consumer reads only its module and its dependencies, and rule `public_tested` runs
   (TESTS_FORMAT.md, "Contracts of consumers"; needs `SYSTEM FLUSH LOGS` and query
   logging on the server).

A step runs only when the steps before it passed; the later ones are reported as not
run. The tests run on a proven schema only, so that a failure names its real cause (a
schema file edited by hand fails `consistency`, not a test). Needs what the steps need: `test_environment: true` (checked before anything
else), permission to create scratch databases, the git history of `REF`; every scratch
database is dropped afterwards. The error of the run is the error of the step that did
not pass: its own (e.g. `sql_failed` for a migration the server refuses in the upgrade
path, `database_unavailable`), or the verdict of its report (`lint_failed`,
`inconsistent`, `tests_failed`); its code gives the exit code, 0 when all passed. An error of the server with a known code gets a `hint:` line
(DESIGN.md, "Check zones"; every command prints it). Text output: `== <step>: ok |
failed | error | not run` and the output of the step's command, the settings of the
session not of tier Production after the install, then `all checks passed` or `did not
pass: <steps>`; json: `{"checks": [{"name", "status", "error", "lint",
"install": {"plan", "settings"}, "tests", "consistency"}]}` (the report of each step as
its command prints it in json; empty fields omitted).

## check consistency — v0.1

```
modhouse check consistency --base-ref REF [selection] [--skip-tag T] [--isolated [--parallel N]] [--update] [--format text|json]
```

`schema(REF) + migrations(HEAD) == schema(HEAD)`, reported per module (TESTS_FORMAT.md):
by default one pair of scratch databases holds the selected modules with their
dependencies; `--isolated` checks every selected module in a pair of its own with only
its dependencies (slower), `--parallel` modules at the same time (default 4). Needs
the git history of `REF` (CI: full clone), permission to create scratch databases and
`test_environment: true`; scratch databases are dropped afterwards; no modhouse state of
the connected database is read or required. Also fails when `schema.lock` of a module does
not match a fresh install of its `schema/`, or is missing for a module with `schema/`.
An object that differs whose schema file changed since `REF` gets one more problem:
the file does not create what the migrations give, so it was edited without a
migration (`schema/` is written by `schema refresh`: change the object with a
migration and run `schema refresh`, or revert the edit; json `edited`, object → file).
The tests of the new migrations (`tests/migrations/<version>/`, TESTS_FORMAT.md) run on
the upgrade path; they need `connection.http_url`, and `--update` writes their results
as `test --update` does (`modhouse check` has no such flag).
Differences → exit 2 (`inconsistent`); otherwise a failed test of a migration → exit 2
(`tests_failed`). Text output: `<module>: consistent (N object(s)[, M case(s) of tests
of migrations passed])` or the list of problems per module, `wrote <path>` per file of
`--update`; json: `{"unchanged", "modules": [{"name", "diff", "schema_lock", "tests"}],
"updated"}` (`diff` as in `diff --format json`, upgrade path = source, fresh install =
target; `tests` as the cases of `test`).

## schema dump — v0.1

Generate `schema/` files from a live database.

```
modhouse schema dump --module M [--objects PATTERN] [--out DIR] [--format text|json]
```

- One file per object (`<name>.sql`); an object keeps the file it has in the module (in
  whatever folder), a new one goes to the root of the output directory; default output
  `modules_dir/M/schema`; `schema.lock` is written next to the output
  directory (`--out DIR` → `DIR/../schema.lock`).
- Objects of other modules (inventory), state tables and `.inner*` tables are skipped,
  and so are objects without the module's `prefix` when it has one. The inventory is
  `schema/` of the other modules, so tables created by the migrations of a
  migration-only module (or by another tool) are taken as well; use a prefix or
  `--objects` (comma-separated glob patterns) to exclude them.

Object kind (`schema.lock`, MODULE_FORMAT.md): what the server says — `dict` (created
by `CREATE DICTIONARY`), `view`, `rmv` (materialized view with `REFRESH`), `mv`,
`table` (also a table with the `Dictionary` engine), `other` (any other kind).

Built-in transforms, in order:

1. A literal `${` in the DDL is escaped as `$${`, so that it survives variable
   substitution.
2. Inside string literals: unescape `\n` (ClickHouse prints multi-line dictionary
   queries with `\n` escapes; the value is the same, an escaped backslash `\\n` is
   kept).
3. Strip the dumped database outside string literals where it qualifies an object of
   that database, on the tokens as canonical DDL does (TESTS_FORMAT.md): `db.x` of a
   column `x` of a Nested `db`, or of a table alias named like the database, stays;
   other databases may be referenced on purpose. Before a call (a parameterised view) it
   becomes `${<dump.database_var>}` (kept without it). Inside literals (dictionary `DB '...'`, qualified names in
   dictionary queries, a literal equal to the database name inside a dictionary query,
   e.g. `WHERE database = ''db''`) the database name is replaced by `${<dump.database_var>}` when
   configured and kept otherwise: it must not be stripped there, because a dictionary
   query does not resolve unqualified names in its `DB`.
4. `CREATE TABLE | DICTIONARY | MATERIALIZED VIEW` → add `IF NOT EXISTS`;
   `CREATE VIEW` → `CREATE OR REPLACE VIEW`.
5. Add `ON CLUSTER '<cluster>'` in cluster topology, except objects allowed
   `on_cluster` (RMVs, `objects` of the module).
6. Remove `DEFINER = ... SQL SECURITY DEFINER`.
7. Replicated engines: the path / replica arguments as the statement that defined the
   object wrote them, when there is one (schema refresh): left out when it left them
   out (`Engine('p', 'r')` → `Engine`, `Engine('p', 'r', v)` → `Engine(v)`). Otherwise
   by `dump.replicated_args`: `omit` leaves out the arguments equal to the server's
   `default_replica_path` / `default_replica_name` (`{database}` and `{table}` in them
   expanded), a template replaces them; when unset or not equal, keep them as reported
   (ClickHouse keeps macros such as `{uuid}`, `{shard}`, `{replica}` but expands
   `{database}`), with the database name in the path turned back into `{database}`.
   Other engine arguments are kept.

A live database has no history: a password is written as the server shows it,
`PASSWORD '[HIDDEN]'`, which rule `hidden_secret` refuses until the author writes the
placeholder. `schema refresh` writes files from the history of each object instead
(below); it uses these transforms only for an object whose definition is not one
statement.

Writing a full dump removes the `.sql` files under the output directory and its
subfolders first (folders left empty are removed), so dropped objects disappear; with
`--objects` other files are kept and the objects are merged into the existing
`schema.lock`. `schema dump` also writes `schema.lock` of the module (with each object's
`file`).

## init — v0.2

```
modhouse init [--ci gitlab|github] [--topology single|cluster] [--dir DIR]
```

Scaffolds a project from the templates of `examples/standalone`: `modhouse.yaml`, a sample
module with schema, migration, contract and scenario, CI pipeline, docker-compose with
ClickHouse (cluster: "cluster of one" with macros and embedded Keeper). Refuses to
overwrite existing files.

---

## schema refresh — v0.1

```
modhouse schema refresh [--module M]... --base-ref REF [--format text|json]
```

`--module` is repeatable (or comma-separated); without it every module with `schema/` is
refreshed. One scratch install serves all of them: install `schema/` of `REF` into a scratch database (requires `test_environment: true`;
usually a local ClickHouse), apply HEAD migrations, `schema dump` the result into `schema/` of HEAD and regenerate `schema.lock`.
The engineer writes only the migration and commits the refreshed `schema/` +
`schema.lock`. Before anything is installed, `REF` must be a base for the migrations of
HEAD, in the refreshed modules and their dependencies; otherwise refresh fails (exit 2, `refresh_refused`,
`BaseRefError`): a module whose `schema.lock` at `REF` records an older `migration` than
its newest migration at `REF` (its schema leaves that migration out, which would then
not run: pick an earlier ref; a lock at `REF` that cannot be read is not checked), and a
migration at `REF` that HEAD does not have (its change would be written into `schema/`
of HEAD without it: rebase the branch first). The written `schema.lock` records the
newest migration of HEAD (`migration`, MODULE_FORMAT.md). What refresh cannot write
into `schema/` is refused before anything is installed too (exit 2, `UnmodeledError`),
in the migrations the install runs (those `REF` does not have): `CREATE FUNCTION` (a
function is global: it would stay on the test server, and a fresh install of `schema/`
does not create it; functions come in v0.2), and with `--module` a new migration of a
module that is installed as a dependency but not refreshed, or a statement that changes
an object of such a module (its change would be in no schema file: refresh that module
too). Every object is installed (including `external` ones) so that the dump is
complete, in order C by the references of the schema files (the locks of `REF` and HEAD
may be missing or stale; the proof below checks the result); the scratch database must
be empty. Each module gets the objects of its
`schema/`, and an object that no `schema/` declares yet (a new migration) goes to the
module whose migrations created it, also when another module has no prefix. Text output
lists the files per module; json is the list of dumps. Library:
`Engine.RefreshSchemas(ctx, modhouse.BaseFS(base), modhouse.Modules(modules...))` on a scratch
database created by the caller. The CLI creates
`modhouse_scratch_<UTC time>_<random>` (`ON CLUSTER` in cluster topology) on the
configured server, drops it afterwards (bounded by 2 minutes, also after a failure and
after Ctrl+C or SIGTERM), warns of the scratch databases older than an hour that a
killed run left over (it drops none: another run could use one) and reads `REF` from
git (`git archive` of `modules_dir`; a `modules_dir` absent at `REF` is empty). With
`dump.database_var`, that variable is set to the scratch database during the installs,
so that dictionaries resolve their tables and the dump turns the name back into the
variable.

**No reverse substitution** (DESIGN.md, "Schema refresh"). The installs run with the
real values of the variables (dictionaries load with their credentials, refreshable
views refresh), and the install records every script it runs. For every object the
canonical DDL of the scratch install is compared with its `schema.lock` entry, the
placeholders of the entry expanded with the values of the refresh and formatted by this
server: equal → the object did not change, **its file (placeholders, comments,
formatting) and its lock entry are kept verbatim** (text output: "N unchanged kept
verbatim"; json `verbatim`). Any other object (new, changed by a migration, edited by
hand, no lock yet) is written from **the statement that defined it last** in the
scripts the install ran (a lexical pass: `CREATE`, `DROP` of one name or several,
`RENAME`, `EXCHANGE`, `ALTER`, `DETACH`; a `CREATE … IF NOT EXISTS` of an existing object
and an `ALTER` that is a mutation or a partition operation change nothing; `REPLACE
TABLE` and `ATTACH` give an object whose definition is taken from the server, never from
a definition before them). The file of an object a migration dropped is removed; an
object a migration renamed moves to a file of its new name in the folder of its old
file:

- **a full `CREATE` changed by nothing but its name**: the file is that statement — a
  schema file of the base byte for byte, a migration statement with the final name
  (unqualified), `IF NOT EXISTS` where rule `idempotent_ddl` needs it and `ON CLUSTER`
  where the topology wants it (not for an object allowed `on_cluster`); its placeholders, comments and
  statement-level `SETTINGS` stay. The lock entry is the canonical DDL of the server
  with the placeholders of the statement, by position: the server formats the
  statement with a marker in place of each string literal with a placeholder and each
  setting `name = ${VAR}` (only formatted, nothing installed), and that text is aligned
  with its canonical DDL token by token; every marker gives its place. Values may be
  empty or equal to each other or to another literal. Only a value the server shows
  where the statement does not write it fails the refresh (exit 2, `ProvenanceError`):
  the placeholder could be in either place. A password stays `'[HIDDEN]'` in the lock;
- **`ALTER`ed after its definition, `CREATE … AS other`, `CREATE TABLE … AS SELECT`, or
  without a definition in the history**: dumped (the built-in transforms above; the Keeper arguments of a replicated engine as the definition wrote
  them, transform 7; what the server does not keep comes from the definition: `EMPTY`
  of a materialized view, and the settings of a query in the `SETTINGS` of a `CREATE
  TABLE`, such as `allow_suspicious_low_cardinality_types`, without which the table
  cannot be created again). The placeholders (other than `database_var`) of its
  definition and of the `ALTER`s after it are put back into the file and the lock
  entry by position, as above: each statement is formatted by the server with its
  markers (an `ALTER` as the server formats an `ALTER`) and aligned with the DDL; a slot
  two statements write gets the placeholder, or the plain value, of the later one. The
  semantics of `ALTER` are not recomputed: a slot is where the server shows its value,
  at the place the statement writes it (the commands of an `ALTER`, without its header
  and the parentheses the server prints around each). Placed is a placeholder in a
  string literal or as the value of a setting (`name = ${N}`), in any command; one in a
  `CREATE … AS`, `REPLACE TABLE` or `ATTACH`, one the server shows as code
  (`INTERVAL ${N} DAY`, `Decimal(${P}, 2)`, an identifier), or a value the server shows
  where no statement writes it fails the refresh (exit 2, `ProvenanceError` with the
  object and the file and line of the statement): "redefine the object with a full
  CREATE in a migration". Rule `alter_of_templated_object` of `lint --base-ref` finds the
  first two kinds before.

**The proof**, after every refresh, also when no file changed: the written `schema/` and
`schema.lock` of the modules are installed into a second scratch database with the same
values (fresh, in order C by the references of the files), and every object of the
refreshed modules there is compared with the first install as `check consistency`
compares (canonical DDL, objects on one side only, the tables a view fires on); the
lock entry of every object not kept verbatim, its placeholders expanded, is compared
with its object too. A difference fails the refresh (exit 2, `ProofError` with the
diff, "- history, + written") and nothing is written. A file kept verbatim that
differs was edited without a migration, and the error says so: change the object with
a migration and run `schema refresh`, or revert the edit (refresh does not overwrite
it). A hand edit of an object that a migration changes too is not seen: the file is
rewritten from the history. The proof
finds what the lexical pass cannot know, e.g. a column added by `ALTER` under
`data_type_default_nullable` (not Nullable before 26.10) that the `CREATE` of the file
makes Nullable. Library: `WithScratch` gives the Engine the second database (the CLI
creates it like the first); without it refresh fails with `ErrNoScratch`.

**The object graph is proven before the dump** (DESIGN.md, "Order"); every problem is
listed and refresh fails (exit 2) before writing anything:

- **an object the database does not list:** a schema file whose `CREATE` ran and left
  nothing in `system.tables` (a function, a global object) — modhouse manages the
  objects of the database;
- **a schema file with no object behind it:** neither the schema of `REF` nor a migration
  creates it (a new object of an installed module needs a migration that creates it;
  refresh then writes its file);
- **references the graph cannot see** are refused at their line of the schema file: a
  dictionary or Join table named by an expression (`dictGet(concat('d_', 'a'), …)`,
  `currentDatabase() || '.d'`), a `Merge` engine or `merge()`, `remote()`,
  `remoteSecure()`, `cluster()`, `clusterAllReplicas()`; the fix is a literal name, or
  the object declared opaque (`opaque: true` in `objects` of its module.yaml,
  MODULE_FORMAT.md), which makes it an initiator;
- **the server's own records** must be found by the scan: `loading_dependencies_*`, the
  tables an MV fires on (`dependencies_*`), `target_table` (26.8+), and the tables a
  `DESCRIBE (SELECT …)` of every view and MV logs in `system.query_log` (transitive;
  parameterised views are not probed); a name the scan finds that does not exist (a
  dictionary, a `TO` target) is a problem too;
- **an MV that fires on no table**: it reads objects of the database (not of another
  database or a table function), but no table lists it in `dependencies_*`, so no
  insert fires it — seen on an upgrade path where an MV was dropped without `SYNC` and
  created again (MIGRATION_PLAYBOOK.md); the scratch install of refresh is that upgrade
  path (base, then the new migrations);
- **data-flow probe**: one row of defaults is inserted into every table of a local
  storage engine (MergeTree family, Log family, Memory, Null, Set, Join, Distributed,
  KeeperMap, EmbeddedRocksDB; not into a Buffer, whose flush runs in the server's
  context, nor into streaming or external engines); the materialized views that fired
  (`system.query_views_log`, attributed through `initial_query_id`) must equal those
  the graph expects, transitively through MV targets and `Distributed` destinations
  (the views behind a `Buffer` fire at its flush and are not expected); every probe runs on one server, whose logs are flushed with a local
  `SYSTEM FLUSH LOGS query_log, query_views_log` (only the logs it reads; `ON CLUSTER` would be a distributed DDL task queued with all
  others); on one shard `Distributed` writes to the local replica;
- **dictionaries** with a `CLICKHOUSE` source of this server (no `HOST`) are loaded
  (`SYSTEM RELOAD DICTIONARY`): one that does not load fails with the server's error;
- **refreshable views**: the first refresh must succeed (watched in
  `system.view_refreshes`; one created with `EMPTY`, as the statement that defined it
  says, is refreshed first with `SYSTEM REFRESH VIEW`); a failed attempt fails refresh
  even when a retry of the server would succeed; a refresh still running after one
  minute (a source that does not answer from the test server) is a warning naming the
  view, which stays unproven, and refresh goes on;
- refreshes and dictionaries are probed before the data-flow probe: they see the
  database as installed, not the probe's rows;
- **cycles order cannot fix** (R2): an MV firing on an RMV without `TO` that is not
  created `EMPTY`, an MV firing on a self-filling engine (`MaterializedPostgreSQL`) fail
  with advice; an MV firing on an engine not known to be passive or on an MV without
  `TO` is a warning.

The probes need `SYSTEM FLUSH LOGS` and the system logs `query_log` and
`query_views_log` (on by default). The class and references of every object are written
to `schema.lock` (MODULE_FORMAT.md).

**The order of the lock is proven after the dump**: the objects of the refreshed modules
are dropped from the scratch database in the reverse of the order of their new
`schema.lock` (`after`) with `check_referential_table_dependencies = 1`. The server
refuses (code 630) to drop an object a view, an MV or a dictionary still depends on: such
a refusal is an edge the lock lacks, which `install` could break, and refresh fails with
`*ddl.UnprovedOrderError` naming the object (exit 1; a defect of modhouse's graph, to be
reported). The scratch database is empty afterwards.

## diff — v0.1

```
modhouse diff --source DSN --target DSN [--format text|json]
```

Canonical DDL diff of two databases (TESTS_FORMAT.md; both formatted by the source
server; state tables and `.inner*` tables excluded), a line diff per different object,
and the tables each materialized view of both databases fires on
(`system.tables.dependencies_table`: an edge the DDL does not show; a view dropped
without `SYNC` and re-created has been seen without it), `fires differently: …` per
view. Differences → exit 2. `check consistency` and `modhouse check` compare the same.

## doctor — v0.2

```
modhouse doctor [--format text|json]
```

Cluster readiness: cluster present in `system.clusters`, all replicas reachable, macros
`{cluster}`, `{shard}`, `{replica}` on every host, Keeper available (and
`keeper_map_path_prefix` when lock is enabled), `distributed_ddl_queue` not stuck, no
read-only replicas, replication queue lag, minimal ClickHouse version. Problems → exit 2.

## affected — v0.2

```
modhouse affected --base-ref REF [--format text|json]
```

Modules with changed files since `REF` plus their transitive dependants, in install order.

## version — v0.1

```
modhouse version
```

Prints the version of the binary (`dev` for a build without release metadata); JSON
`{version}`.
