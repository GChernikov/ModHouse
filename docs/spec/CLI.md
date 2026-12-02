# Commands

What each command of `modhouse` is for, what it changes and what it needs, then the
details. What the commands print and how they exit: [Output and exit codes](OUTPUT.md).

## Overview

| When | Command | What it does | What it changes |
|---|---|---|---|
| While you write a change | [`schema refresh`](#schema-refresh) | rewrite schema/ and schema.lock of the modules from their migrations | files; scratch databases |
|  | [`lint`](#lint) | check the files of the project against the rules, without a database | nothing |
|  | [`check`](#check) | run the checks of a pull request: lint, consistency, a fresh install and the tests | scratch databases |
|  | [`check consistency`](#check-consistency) | prove that the base schema plus the new migrations gives schema/ | scratch databases |
|  | [`test`](#test) | run the tests of the modules against an installed database | reads the database; scenarios replace its data |
| Deploying | [`plan`](#plan) | show what install would do, without changing anything | nothing |
|  | [`install`](#install) | install new modules and apply pending migrations to a database | the database |
|  | [`status`](#status) | show the installed modules and their applied and pending migrations | nothing |
|  | [`verify`](#verify) | check that every object of schema/ exists where it should | nothing |
| Taking a database over | [`schema dump`](#schema-dump) | write schema/ and schema.lock of a module from a live database | files |
|  | [`adopt`](#adopt) | take over a database that already has the schema of the modules | the state tables |
| Fixing a stand | [`rollback`](#rollback) | roll back applied migrations on a database where rollback is allowed | the database |
|  | [`reapply`](#reapply) | run a changed migration again: its Down as applied, then its new Up | the database |
| Other | [`diff`](#diff) | compare the schemas of two databases | nothing |
|  | [`version`](#version) | print the version of modhouse | nothing |

The flags every command takes: [Global flags](#global-flags).

---

## schema refresh

Rewrite schema/ and schema.lock of the modules from their migrations.

Run it after you write or change a migration, and commit what it writes together with the migration. You never edit `schema/` by hand.

```
modhouse schema refresh [--module M]... [--base-ref REF] [--format text|json]
```

- **Changes:** the files `schema/` and `schema.lock` of the refreshed modules; scratch databases on the server, dropped afterwards.
- **Needs:** `test_environment: true`; a [base revision](#base-revision) with its git history.
- **Exit 2 on:** the schema cannot be written from the history, or the written files do not give what the migrations give (nothing is written then).

```bash
modhouse schema refresh
modhouse schema refresh --module shop   # the first time, before schema/ exists
```

| Flag | Use it to |
|---|---|
| `--module M` | refresh only these modules (repeatable); needed the first time, when the module has no `schema/` yet |
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |

### Details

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
newest migration of HEAD (`migration`, [MODULE_FORMAT.md](MODULE_FORMAT.md)). What refresh cannot write
into `schema/` is refused before anything is installed too (exit 2, `UnmodeledError`),
in the migrations the install runs (those `REF` does not have): `CREATE FUNCTION` (a
function is global: it would stay on the test server, and a fresh install of `schema/`
does not create it), and with `--module` a new migration of a
module that is installed as a dependency but not refreshed, or a statement that changes
an object of such a module (its change would be in no schema file: refresh that module
too). Every object is installed (including `external` ones) so that the dump is
complete, in order C by the references of the schema files (the locks of `REF` and HEAD
may be missing or stale; the proof below checks the result); the scratch database must
be empty. Each module gets the objects of its
`schema/`, and an object that no `schema/` declares yet (a new migration) goes to the
module whose migrations created it, also when another module has no prefix. Text output
lists the files per module; json is the list of dumps. Refresh creates the scratch
database `modhouse_scratch_<UTC time>_<random>` (`ON CLUSTER` in cluster topology) on the
configured server, drops it afterwards (bounded by 2 minutes, also after a failure and
after Ctrl+C or SIGTERM), warns of the scratch databases older than an hour that a
killed run left over (it drops none: another run could use one) and reads `REF` from
git (`git archive` of `modules_dir`; a `modules_dir` absent at `REF` is empty). With
`dump.database_var`, that variable is set to the scratch database during the installs,
so that dictionaries resolve their tables and the dump turns the name back into the
variable.

**No reverse substitution** ([DESIGN.md, "Schema refresh"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#schema-refresh)). The installs run with the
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
makes Nullable. The second scratch database is created like the first.

**The object graph is proven before the dump** ([DESIGN.md, "Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)); every problem is
listed and refresh fails (exit 2) before writing anything:

- **an object the database does not list:** a schema file whose `CREATE` ran and left
  nothing in `system.tables` (a function, a global object) — ModHouse manages the
  objects of the database;
- **a schema file with no object behind it:** neither the schema of `REF` nor a migration
  creates it (a new object of an installed module needs a migration that creates it;
  refresh then writes its file);
- **references the graph cannot see** are refused at their line of the schema file: a
  dictionary or Join table named by an expression (`dictGet(concat('d_', 'a'), …)`,
  `currentDatabase() || '.d'`), a `Merge` engine or `merge()`, `remote()`,
  `remoteSecure()`, `cluster()`, `clusterAllReplicas()`; the fix is a literal name, or
  the object declared opaque (`opaque: true` in `objects` of its module.yaml,
  [MODULE_FORMAT.md](MODULE_FORMAT.md)), which makes it an initiator;
- **the server's own records** must be found by the scan: `loading_dependencies_*`, the
  tables an MV fires on (`dependencies_*`), `target_table` (26.8+), and the tables a
  `DESCRIBE (SELECT …)` of every view and MV logs in `system.query_log` (transitive;
  parameterised views are not probed); a name the scan finds that does not exist (a
  dictionary, a `TO` target) is a problem too;
- **an MV that fires on no table**: it reads objects of the database (not of another
  database or a table function), but no table lists it in `dependencies_*`, so no
  insert fires it — seen on an upgrade path where an MV was dropped without `SYNC` and
  created again ([MIGRATION_PLAYBOOK.md](../guides/MIGRATION_PLAYBOOK.md)); the scratch install of refresh is that upgrade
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
to `schema.lock` ([MODULE_FORMAT.md](MODULE_FORMAT.md)).

**The order of the lock is proven after the dump**: the objects of the refreshed modules
are dropped from the scratch database in the reverse of the order of their new
`schema.lock` (`after`) with `check_referential_table_dependencies = 1`. The server
refuses (code 630) to drop an object a view, an MV or a dictionary still depends on: such
a refusal is an edge the lock lacks, which `install` could break, and refresh fails with
`*ddl.UnprovedOrderError` naming the object (exit 1; a defect of ModHouse's graph, to be
reported). The scratch database is empty afterwards.

---

## lint

Check the files of the project against the rules, without a database.

Fast feedback while you edit; `check` runs it first.

```
modhouse lint [--module ...] [--base-ref REF] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** nothing but the files; a [base revision](#base-revision) only for the rules that compare with one.
- **Exit 2 on:** a project error or a violation of a rule of level `error`.

```bash
modhouse lint
modhouse lint --module shop --base-ref origin/main
```

| Flag | Use it to |
|---|---|
| `--module a,b` | check these modules and their dependencies |
| `--base-ref REF` | also run the rules that compare with REF (`migration_order`) |

### Details

- `--base-ref REF` ([Base revision](#base-revision); default `base_ref` of the
  configuration): also runs rule `migration_order` against REF (migrations added since
  REF must be newer than every migration of the same module at REF). A REF without
  modules (the change that adds the first ones) is an empty project: every module is
  new.

- Runs the project errors and the rules whose level is not `disabled` ([MODULE_FORMAT.md](MODULE_FORMAT.md),
  [RULES.md](RULES.md)). A violation of level `warning` is printed with `warning:` before
  its message and does not fail: exit 2 only for an `error`. The last line counts both:
  `1 error(s), 2 warning(s) in 3 module(s)`. In JSON every violation has `level`
  (`error` or `warning`).
- With `--module`, checks the selected modules and their dependencies only.
- Deterministic: modules in install order (name as tie-breaker), all violations
  collected, output sorted by file and line.

---

## check

Run the checks of a pull request: lint, consistency, a fresh install and the tests.

Run it before you push and in the CI of every pull request. A step runs only when the steps before it passed.

```
modhouse check [--base-ref REF] [selection] [--skip-tag T] [--timeout D] [--format text|json]
```

- **Changes:** nothing on the connected database; scratch databases on its server, dropped afterwards.
- **Needs:** `test_environment: true`; permission to create databases; a [base revision](#base-revision) with its git history; `connection.http_url` when there are scenarios.
- **Exit 2 on:** the finding of the step that failed: a rule, an inconsistent schema, a failed verification or test.

```bash
modhouse check
modhouse check --base-ref origin/main   # in CI: the base of the pull request
```

| Flag | Use it to |
|---|---|
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |
| `--module a,b` | check these modules and their dependencies |
| `--skip-tag T` | leave out the objects tagged T ([Module selection flags](#module-selection-flags)) |
| `--timeout D` | time limit of the tests per module (default 10m) |

### Details

The checks of a project's CI in one run ([DESIGN.md, "Check zones"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#check-zones), zone 2), in order:

1. `lint --base-ref REF`;
2. `check consistency --base-ref REF`: the proof of `schema/`, the comparison `schema
   refresh` ends with;
3. `install`: a fresh install of HEAD into a new scratch database, as `install` does on
   production (plan, state tables, lock, verify), with `dump.database_var` set to the
   scratch database;
4. `test` on that database, scenarios included (`--timeout` per module, default
   10m), with what the contracts read taken from `system.query_log`: a query of a
   consumer reads only its module and its dependencies, and rule `public_tested` runs
   ([TESTS_FORMAT.md, "Consumer contracts"](TESTS_FORMAT.md#consumer-contracts); needs `SYSTEM FLUSH LOGS` and query
   logging on the server).

A step runs only when the steps before it passed; the later ones are reported as not
run. The tests run on a proven schema only, so that a failure names its real cause (a
schema file edited by hand fails `consistency`, not a test). Needs what the steps need: `test_environment: true` (checked before anything
else), permission to create scratch databases, the git history of `REF`; every scratch
database is dropped afterwards. The error of the run is the error of the step that did
not pass: its own (e.g. `sql_failed` for a migration the server refuses in the upgrade
path, `database_unavailable`), or the verdict of its report (`lint_failed`,
`inconsistent`, `tests_failed`); its code gives the exit code, 0 when all passed. An error of the server with a known code gets a `hint:` line
([DESIGN.md, "Check zones"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#check-zones); every command prints it). Text output: `== <step>: ok |
failed | error | not run` and the output of the step's command, the settings of the
session not of tier Production after the install, then `all checks passed` or `did not
pass: <steps>`; json: `{"checks": [{"name", "status", "error", "lint",
"install": {"plan", "settings"}, "tests", "consistency"}]}` (the report of each step as
its command prints it in json; empty fields omitted).

---

## check consistency

Prove that the base schema plus the new migrations gives schema/.

The second step of `check`, on its own: run it to see only this proof, or to write the expected results of the tests of new migrations.

```
modhouse check consistency [--base-ref REF] [selection] [--skip-tag T] [--isolated [--parallel N]] [--update] [--format text|json]
```

- **Changes:** scratch databases on the server, dropped afterwards; with `--update`, the expected results of the tests of migrations.
- **Needs:** `test_environment: true`; a [base revision](#base-revision) with its git history; `connection.http_url` for the tests of migrations.
- **Exit 2 on:** a module whose `schema/` or `schema.lock` differs from what its migrations give, or a failed test of a migration.

```bash
modhouse check consistency
modhouse check consistency --isolated --module shop
```

| Flag | Use it to |
|---|---|
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |
| `--isolated` | check every module in databases of its own, with only its dependencies (slower) |
| `--parallel N` | modules checked at the same time with `--isolated` (default 4) |
| `--update` | write the results of the tests of migrations into their `.csv` |

### Details

`schema(REF) + migrations(HEAD) == schema(HEAD)`, reported per module ([TESTS_FORMAT.md](TESTS_FORMAT.md)):
by default one pair of scratch databases holds the selected modules with their
dependencies; `--isolated` checks every selected module in a pair of its own with only
its dependencies (slower), `--parallel` modules at the same time (default 4). Needs
the git history of `REF` (CI: full clone), permission to create scratch databases and
`test_environment: true`; scratch databases are dropped afterwards; no ModHouse state of
the connected database is read or required. Also fails when `schema.lock` of a module does
not match a fresh install of its `schema/`, or is missing for a module with `schema/`.
An object that differs whose schema file changed since `REF` gets one more problem:
the file does not create what the migrations give, so it was edited without a
migration (`schema/` is written by `schema refresh`: change the object with a
migration and run `schema refresh`, or revert the edit; json `edited`, object → file).
The tests of the new migrations (`tests/migrations/<version>/`, [TESTS_FORMAT.md](TESTS_FORMAT.md)) run on
the upgrade path; they need `connection.http_url`, and `--update` writes their results
as `test --update` does (`modhouse check` has no such flag).
Differences → exit 2 (`inconsistent`); otherwise a failed test of a migration → exit 2
(`tests_failed`). Text output: `<module>: consistent (N object(s)[, M case(s) of tests
of migrations passed])` or the list of problems per module, `wrote <path>` per file of
`--update`; json: `{"unchanged", "modules": [{"name", "diff", "schema_lock", "tests"}],
"updated"}` (`diff` as in `diff --format json`, upgrade path = source, fresh install =
target; `tests` as the cases of `test`).

---

## test

Run the tests of the modules against an installed database.

`check` runs them on a fresh install; run `test` on its own on a database you installed, or with `--no-scenarios` after a deployment.

```
modhouse test [selection] [--skip-tag T] [--no-scenarios] [--update] [--timeout D] [--format text|json]
```

- **Changes:** with scenarios, the data of the connected database: the non-empty MergeTree tables of the project are truncated and loaded; with `--update`, the expected results.
- **Needs:** the modules installed; for scenarios `test_environment: true` and `connection.http_url`.
- **Exit 2 on:** a failed test.

```bash
modhouse test
modhouse test --no-scenarios   # after a production deployment: reads only
```

| Flag | Use it to |
|---|---|
| `--no-scenarios` | run only the checks that read: smoke, contracts, module dependencies |
| `--update` | write the result of each query into its expected `.csv` |
| `--module a,b` | test these modules and their dependencies |
| `--timeout D` | time limit per module (default 10m) |

### Details

Smoke, contracts (by object and the queries of consumers), scenarios, module dependencies. Runs against the connected database (modules must be installed).
`--timeout`: per module, default 10m. Smoke and contracts run for every selected module,
with or without scenarios. `test` reads no ModHouse state: the schema may have been
installed by `modhouse install` or by any other means.

**Safety:** scenarios truncate the non-empty MergeTree tables declared by every module of
the project ([TESTS_FORMAT.md, "Lifecycle"](TESTS_FORMAT.md#lifecycle-per-scenario)) and load data. Unless
`test_environment: true` ([CONFIG.md](CONFIG.md)), `test` refuses before touching anything (exit 1)
when a selected module has scenarios; the setting is a statement of whoever configures
the environment, which ModHouse cannot check. `--no-scenarios` runs only the checks
that read (smoke, contracts, module dependencies), e.g. after a production
deployment. Scenarios run over `connection.http_url`; without it `test` refuses
the same way (`config_invalid`).

`--update` writes the result of each query of `expect/` without an `.error` into its
`.csv`, each run twice and an unstable result refused ([TESTS_FORMAT.md](TESTS_FORMAT.md), "modhouse test
--update"); text output lists `wrote <path>` for each file written. Updated snapshots stay within `modules_dir`.
Failures → exit 2.

Output: text prints every failed case (`FAIL <module>/<case>` and the failure) and
every skipped case (`SKIP <module>/<case>` and the reason),
`<module>: N passed, M failed[, K skipped]` per module and a total; json is the report
`{"modules": [{"name", "cases": [{"name", "failure", "skipped"}]}], "updated": [path]}`
(`failure`, `skipped` and `updated` omitted when empty). Skipped cases do not fail the run. Bad test files, no connection and the scenario guard are errors
(exit 1); the report printed up to that point is kept.

---

## plan

Show what install would do, without changing anything.

Read it before a deployment: the order, the migrations to run and the statements that destroy data.

```
modhouse plan [selection] [--skip-tag T] [--to VERSION | --adopt] [--explain] [--format text|json]
```

- **Changes:** nothing; takes no lock.
- **Needs:** a connection to the database.
- **Exit 2 on:** a project error, or a failed precondition of `--adopt`.

```bash
modhouse plan
modhouse plan --explain --module shop
```

| Flag | Use it to |
|---|---|
| `--to VERSION` | plan `install --to VERSION` |
| `--adopt` | plan `adopt` instead of `install` |
| `--explain` | for every object to install, its place in the order and why |

### Details

`--to VERSION` plans `install --to VERSION`, with its refusals.

Output: cluster mode (fresh / managed), module order, per module: install state, the
number of schema objects before the tail (bootstrap; skipped ones counted), pending
migrations, each with the statements of its Up that destroy data (`destructive, line N:
DROP TABLE t drops its data`; JSON `destructive: [{line, what}]`; rule
`destructive_change`, which `install` does not apply); then the tail and its objects ([MODULE_FORMAT.md](MODULE_FORMAT.md), "Order of a fresh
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
from the locks of the project with the `graph` config ([CONFIG.md](CONFIG.md)), and a class that
differs from the lock says so (run `schema refresh`); and its position — `<n>` in its
module, `tail <n>` or `skipped` — with the reason (`passive: before the triggers of the
module`, `trigger: …`, `initiator: flows start after every module is built`,
`references <objects> of the tail`, `tag external`, `references skipped <object>`).

---

## install

Install new modules and apply pending migrations to a database.

The one command of a deployment job. A fresh database is installed from `schema/`; an installed one gets its pending migrations. Then the result is verified.

```
modhouse install [selection] [--skip-tag T] [--to VERSION] [--dry-run [--show-values]] [--no-verify] [--allow-out-of-order] [--no-lock] [--format text|json]
```

- **Changes:** the database: its objects and the state tables; takes the lock.
- **Needs:** the privileges of the statements to run (checked before anything is applied).
- **Exit 2 on:** a project error; a database not taken over yet (`adopt`); an edited or out-of-order migration; existing objects that differ from `schema.lock`; a failed verification.

```bash
modhouse plan      # read it first
modhouse install
modhouse install --dry-run   # print the statements only
```

| Flag | Use it to |
|---|---|
| `--module a,b` | install these modules and their dependencies |
| `--to VERSION` | stop at VERSION; the later migrations stay pending |
| `--dry-run` | print the statements, execute and record nothing (`--show-values` with the values of variables) |
| `--no-verify` | skip the verification afterwards |
| `--allow-out-of-order` | apply a migration older than the latest applied one (development databases) |
| `--no-lock` | do not take the lock |
| `--skip-tag T` | leave out the objects tagged T |

### Details

1. The project errors ([RULES.md](RULES.md)) of the selected modules; one → exit 2 before
   any change. The rules do not run: they never stop a deployment. `plan`, `adopt` and
   `reapply` check the same.
2. Variables of the selected modules are checked against `vars`.
3. Mode detection. No state tables but `schema/` objects exist:
   - with `adopt.auto: true` ([CONFIG.md](CONFIG.md)) → **auto-adopt**: preconditions, then as
     `adopt`, then continue with step 5 (lets a deployment via container entrypoint
     take over a database without a manual step);
   - otherwise unmanaged-schema guard → exit 2, suggests `adopt`.
4. **Preflight**, when the plan is not empty and not `--dry-run`, before the
   lock and anything else is applied; every problem is listed, exit 1:
   - ClickHouse Cloud (`cloud_mode = 1`) is refused, and so are a database with engine
     `Replicated` outside `topology.mode: replicated` and that mode on a database of
     another engine;
   - in replicated mode ([CONFIG.md, "Replicated mode"](CONFIG.md#replicated-mode)): a refreshable view without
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
5. **Before any change**, every object that already exists in a module to bootstrap
   (one with schema files, on a managed database) is compared with its `schema.lock`
   entry, as `adopt` does: a difference → exit 2 with the diff, because the bootstrap
   records the migrations without running them. When the journal holds an installed
   module that has no files, the error names it as a likely rename. A fresh database has
   nothing to compare; what an interrupted bootstrap created matches the lock; a module
   removed on purpose stops nothing.

   Per module in order: bootstrap (not installed): its passive objects and triggers in
   the order of `schema.lock` (by levels of the graph, `install.parallel` at a time:
   [DESIGN.md, "Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)), its migrations recorded; or apply pending migrations
   (installed). Then **the tail** of the run: the initiators of the bootstrapped modules
   and what references them; then the bootstrapped modules are
   recorded installed ([MODULE_FORMAT.md, "Order of a fresh install"](MODULE_FORMAT.md)). A run that fails
   before leaves them not installed, and a re-run completes them. A pending migration older than the
   latest applied one of the same module → exit 2, unless `--allow-out-of-order`
   (dev databases only). An applied migration whose statements changed → exit 2 (fix
   with `reapply` where rollback is allowed, otherwise with a new migration); a cosmetic
   edit (comments, whitespace, the markers) is not a change.
6. **Auto-verify** after applying, unless `--no-verify`: also after a run that had
   nothing to apply (it is one catalog query and catches objects dropped by hand);
   a failure is exit 2 after the plan was applied. In cluster topology it reads
   `clusterAllReplicas(<cluster>, system.tables)`, so the user needs the privileges for
   that table function and every replica must be reachable.

- `--to VERSION`: the pending migrations of the selected modules (dependencies included)
  with a version up to and including VERSION, in the usual order; the later ones stay
  pending and are not out of order (staged rollouts from one release, bisecting a
  failure, rehearsals of a takeover). Versions are unique in the project, and with
  timestamps as versions this is the history of every module as of VERSION; `--module` narrows it. It only goes
  forward: on a stand, `rollback --to` goes back. Refused before any change:
  - VERSION is no migration of a selected module (`usage`);
  - `target_refused`: the database is not managed (a first install, and an adopt,
    install the last version of the schema), a selected module is not installed (the
    error names the installed ones for `--module`), or VERSION and a newer version of
    its module are applied (the database is past the target).

  A target already reached is a no-op. When migrations after VERSION stay pending, the
  verification checks where the present objects are but not that every object exists
  (those migrations may create the missing ones; where an object should be is taken
  from its schema file, as written for the last version: [research/GUESSES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/GUESSES.md)); the
  result says so (`partly_verified`, JSON `partly_verified: true`). The plan has `to`
  and, per module, `after_target`: the pending migrations left; the text says `after
  VERSION: <n> migration(s) stay pending`.
- `--dry-run`: print the statements that would be executed; nothing is executed or
  recorded. The values of variables are printed as their placeholders
  ([MODULE_FORMAT.md, "SQL file processing"](MODULE_FORMAT.md#sql-file-processing)); `--show-values` prints the values. The same
  holds for `rollback` and `reapply`.
- Lock (`lock.enabled`, default `true`: KeeperMap on a cluster, generations of a
  table on a single server; `--no-lock` skips it for one run): protocol in
  [STATE_TABLES.md](STATE_TABLES.md). A run that waited for the lock
  re-plans and exits 0 when nothing is left.

---

## status

Show the installed modules and their applied and pending migrations.

What a database has: also edited migrations and applied ones without a file. Its JSON is meant for tools, such as an admin API.

```
modhouse status [selection] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** a connection; works on a database ModHouse never installed.

```bash
modhouse status
modhouse status --format json
```

| Flag | Use it to |
|---|---|
| `--module a,b` | these modules and their dependencies |

### Details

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

---

## verify

Check that every object of schema/ exists where it should.

`install` and `adopt` run it at the end; run it on its own to find an object dropped by hand or missing on a replica.

```
modhouse verify [selection] [--skip-tag T] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** a connection; in a cluster, every replica reachable.
- **Exit 2 on:** a missing object or one on the wrong replicas.

```bash
modhouse verify
```

| Flag | Use it to |
|---|---|
| `--module a,b` | these modules and their dependencies |
| `--skip-tag T` | leave out the objects tagged T |

### Details

Missing objects and replica placement (all replicas; exactly one replica of the
cluster for RMVs and objects with `replicas: one` in `objects` of their module; one
replica of every shard with `replicas: one_per_shard`). Differences → exit 2.

---

## schema dump

Write schema/ and schema.lock of a module from a live database.

The first step of taking an existing database over: it describes what is there. Afterwards `schema/` changes only through migrations and `schema refresh`.

```
modhouse schema dump --module M [--objects PATTERN] [--out DIR] [--format text|json]
```

- **Changes:** the files `schema/` and `schema.lock` of the module: a full dump removes the schema files of objects that are gone.
- **Needs:** a connection to the database to describe.

```bash
modhouse schema dump --module shop
modhouse schema dump --module shop --objects 'orders*'
```

| Flag | Use it to |
|---|---|
| `--module M` | the module to write (required) |
| `--objects PATTERN` | only the objects matching these glob patterns; other files kept |
| `--out DIR` | write into DIR instead of `schema/` of the module |

### Details

- One file per object (`<name>.sql`); an object keeps the file it has in the module (in
  whatever folder), a new one goes to the root of the output directory; default output
  `modules_dir/M/schema`; `schema.lock` is written next to the output
  directory (`--out DIR` → `DIR/../schema.lock`).
- Objects of other modules (inventory), state tables and `.inner*` tables are skipped,
  and so are objects without the module's `prefix` when it has one. The inventory is
  `schema/` of the other modules, so tables created by the migrations of a
  migration-only module (or by another tool) are taken as well; use a prefix or
  `--objects` (comma-separated glob patterns) to exclude them.

Object kind (`schema.lock`, [MODULE_FORMAT.md](MODULE_FORMAT.md)): what the server says — `dict` (created
by `CREATE DICTIONARY`), `view`, `rmv` (materialized view with `REFRESH`), `mv`,
`table` (also a table with the `Dictionary` engine), `other` (any other kind).

Built-in transforms, in order:

1. A literal `${` in the DDL is escaped as `$${`, so that it survives variable
   substitution.
2. Inside string literals: unescape `\n` (ClickHouse prints multi-line dictionary
   queries with `\n` escapes; the value is the same, an escaped backslash `\\n` is
   kept).
3. Strip the dumped database outside string literals where it qualifies an object of
   that database, on the tokens as canonical DDL does ([TESTS_FORMAT.md](TESTS_FORMAT.md)): `db.x` of a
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

The generated SQL stays inside the selected schema directory. The directory and its
adjacent `schema.lock` must be ordinary paths rather than symbolic links.

---

## adopt

Take over a database that already has the schema of the modules.

Run it once per environment when you move to ModHouse; afterwards `install` manages the database. With `adopt.auto: true`, `install` does it itself.

```
modhouse adopt [selection] [--skip-tag T] [--no-verify] [--no-lock] [--format text|json]
```

- **Changes:** the state tables: the migrations are recorded as applied; the objects are not touched, except that, coming from a previous migrator, the migrations it had not applied are run; takes the lock.
- **Needs:** the objects of `schema/` in the database and equal to `schema.lock` (coming from a previous migrator: once the migrations it had not applied have run); the preconditions of `adopt` in the configuration.
- **Exit 2 on:** a failed precondition; a missing or different object; a module already installed.

```bash
modhouse plan --adopt
modhouse adopt
```

| Flag | Use it to |
|---|---|
| `--module a,b` | adopt these modules and their dependencies |
| `--no-verify` | skip the verification afterwards |
| `--no-lock` | do not take the lock |
| `--skip-tag T` | leave out the objects tagged T |

### Details

1. Refuse if a selected module is already installed (`adopt_refused`, exit 2).
2. Preconditions: each `adopt.preconditions[].query` must return true; failure → exit 2
   with the precondition name.
3. Every object from `schema/` of the selected modules must exist (missing → exit 2 with
   the list) **and match `schema.lock`** of its module (canonical DDL, [MODULE_FORMAT.md](MODULE_FORMAT.md);
   mismatch → exit 2 with a diff per object). Modules without `schema/` cannot be adopted (nothing to compare
   with) → `adopt_refused`, exit 2. An empty module (no schema or migrations) is adopted
   along: it has nothing to compare and needs no `schema.lock`.
4. Create state tables; write `adopt` events for all migration versions, then version 0
   last.
5. Schema objects are not touched. Auto-verify unless `--no-verify`.

`modhouse plan --adopt` shows the same without changes. `install` performs the same steps
automatically when `adopt.auto: true`.

**From a previous migrator** (`adopt.previous`, [CONFIG.md](CONFIG.md)): the database may be at any
migration of that migrator, not only at the head of `schema/`. The query returns the
names it applied; a migration whose aliases ([MODULE_FORMAT.md, "Aliases"](MODULE_FORMAT.md#aliases)) are all among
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
- After that the previous migrator must not run on the database again: what ModHouse
  executes it does not see.

---

## rollback

Roll back applied migrations on a database where rollback is allowed.

For a stand or a development database: runs the Down of each migration, newest first. Production is fixed with a new migration instead.

```
modhouse rollback [--to VERSION] [--module a,b] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

- **Changes:** the database: the Down sections run, the versions become pending; takes the lock.
- **Needs:** `allow_rollback: true`; a Down section in every migration to roll back.
- **Exit 2 on:** a migration to roll back without a Down.

```bash
modhouse rollback                              # the latest applied migration
modhouse rollback --to 20260101000000 --dry-run
```

| Flag | Use it to |
|---|---|
| `--to VERSION` | roll back every applied version newer than VERSION |
| `--module a,b` | these modules and the modules that depend on them |
| `--dry-run` | print what would run (`--show-values` with the values) |
| `--no-lock` | do not take the lock |

### Details

- With `--to VERSION`: rolls back **every applied version newer than VERSION**, newest
  first; VERSION stays applied, as with `goose down-to` and `install --to`. Versions are
  unique in the project, and with timestamps as versions this is the history of every
  module as of VERSION. VERSION must be a migration of the selected modules, applied or with a file
  (`usage` otherwise); nothing newer applied is a no-op. It does not apply what is
  pending below VERSION: that is `install --to VERSION`.
- Without `--to`: rolls back the most recently applied migration (latest applying
  event; a bootstrap records its migrations at one time, the highest version among them
  is the latest), as `goose down`.
- Modules: every module of the journal; `--module a,b` selects these **and the modules
  that depend on them** (the reverse of `install`, which adds the dependencies): a
  dependent's newer migration may use what is rolled back.
- Runs the `Down` section of each migration **as applied** (`content` in
  `modhouse_versions`), writes a `rollback` event per version ([STATE_TABLES.md](STATE_TABLES.md)). Rows are
  never deleted.
- A migration without a `Down` section (or a version recorded by `bootstrap` / `adopt`,
  whose content has no Down) stops the rollback before anything is executed: exit 2,
  lists the versions.
- After a rollback the versions are pending again; `install` re-applies them.
- Allowed only when `allow_rollback: true` ([CONFIG.md](CONFIG.md)), otherwise exit 1.
- An admin API whose "down" endpoint takes the version to revert passes the version
  applied before it ([MIGRATING.md](../guides/MIGRATING.md#from-another-migration-tool);
  `status --format json` lists the applied versions).

---

## reapply

Run a changed migration again: its Down as applied, then its new Up.

For a migration fixed after it was applied on a stand. Newer migrations stay applied.

```
modhouse reapply VERSION [--module M] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

- **Changes:** the database: one migration; takes the lock.
- **Needs:** `allow_rollback: true`; the statements of the migration changed.
- **Exit 2 on:** a migration whose statements did not change.

```bash
modhouse reapply 20260102000000 --dry-run
```

| Flag | Use it to |
|---|---|
| `--module M` | the module of VERSION, as a cross-check |
| `--dry-run` | print what would run (`--show-values` with the values) |
| `--no-lock` | do not take the lock |

### Details

`Down` of VERSION as applied (`content`), then `Up` of the current file; writes a
`reapply` event with the new checksum and content. Only VERSION is affected (newer
versions stay applied — the author is responsible for compatibility). For fixing a
migration on a stand after merge. Allowed only when `allow_rollback: true`. A
migration whose statements did not change (only comments, whitespace or the markers;
[MODULE_FORMAT.md, "Versioned migrations"](MODULE_FORMAT.md#versioned-migrations)) is refused before any statement, exit 2: its
Down would run for nothing.

---

## diff

Compare the schemas of two databases.

For example a stand and production, or a database before and after a change.

```
modhouse diff --source DSN --target DSN [--format text|json]
```

- **Changes:** nothing.
- **Needs:** the DSNs of both databases.
- **Exit 2 on:** a difference.

```bash
modhouse diff --source "$STAND_DSN" --target "$PROD_DSN"
```

| Flag | Use it to |
|---|---|
| `--source DSN` | the first database (required) |
| `--target DSN` | the second database (required) |

### Details

Canonical DDL diff of two databases ([TESTS_FORMAT.md](TESTS_FORMAT.md); both formatted by the source
server; state tables and `.inner*` tables excluded), a line diff per different object,
and the tables each materialized view of both databases fires on
(`system.tables.dependencies_table`: an edge the DDL does not show; a view dropped
without `SYNC` and re-created has been seen without it), `fires differently: …` per
view. Differences → exit 2. `check consistency` and `modhouse check` compare the same.

---

## version

Print the version of modhouse.

```
modhouse version
```

```bash
modhouse version
```

### Details

Prints the version of the binary (`dev` for a build without release metadata); JSON
`{version}`.

---

## Global flags

| Flag | Env | Meaning |
|---|---|---|
| `--config PATH` | `MODHOUSE_CONFIG` | config file (default `./modhouse.yaml`) |
| `--dsn DSN` | `MODHOUSE_DSN` | overrides `connection` |
| `--format F` | `MODHOUSE_FORMAT` | `text` \| `json`, for every command; default `text`; anything else is a usage error (exit 1), printed as text |
| `--report json=PATH` | | also write the JSON document ([Output](OUTPUT.md#output)) to PATH, with either format and on a failure too (repeatable) |
| `--log-level L` | `MODHOUSE_LOG_LEVEL` | `debug` \| `info` \| `warning` \| `error` (`warn` is `warning`; any case); default `info`; anything else, `info+2` included, is a usage error. The log names the levels the same way |
| `--log-format F` | `MODHOUSE_LOG_FORMAT` | `text` \| `json`; default `text`. With `json` every line of stderr is a JSON record, the final error (`code`, `hint` when known) and the project errors before it included |

Precedence: flags > `MODHOUSE_*` env > file > defaults ([CONFIG.md](CONFIG.md)).

Logs go to stderr; command results to stdout ([Output and exit codes](OUTPUT.md)). At `info` level the tool prints progress
lines per module, schema object, migration and the tail with the outcome
(`applied`, `skipped`, `recorded`). `debug` adds every executed statement.

Connection: `connection.dial_timeout` ([CONFIG.md](CONFIG.md), default 5s) bounds connect + ping;
failure → exit 1. There is no statement timeout by default; ClickHouse settings such as
`max_execution_time` can be set in `connection.settings`.

## Module selection flags

Used by `plan`, `install`, `adopt`, `verify`, `status`, `test`, `check consistency`, `lint`:

| Flag | Meaning |
|---|---|
| `--module a,b` | these modules; empty items are ignored, so a list can be built from env, e.g. `--module core,reports,$EXTRA_MODULES` |
| (none) | all modules |

Dependencies of the selected modules are always included. `rollback` takes `--module`
too, with the modules that depend on the selected ones instead of their dependencies
([rollback](#rollback)).

`--skip-tag T` (repeatable): skip the schema objects tagged `T` (`external`: the tables
of streaming engines; any other tag: a folder of the schema file, [MODULE_FORMAT.md](MODULE_FORMAT.md)) and
every object
that references a skipped one, in `plan`, `install`, `adopt`, `verify`, `test`, `check
consistency`. It affects **schema objects only** (bootstrap, verify, smoke); migrations
always run.

## Base revision

`lint`, `check`, `check consistency` and `schema refresh` compare the working tree with a
base revision of git: the branch a change will be merged into, or the commit a pull
request is based on. `--base-ref REF` names it; without the flag, `base_ref` of the
configuration does ([CONFIG.md](CONFIG.md); `MODHOUSE_BASE_REF` over the file), e.g. `base_ref: main`
for local runs while CI passes the exact commit with the flag. The ref is read as it is
(`git archive REF`), not as the merge base of `HEAD` and REF: a branch behind its base is
rebased first. `check`, `check consistency` and `schema refresh` refuse to run with
neither (exit 1, `usage`) before they connect; `lint` without one skips the rules that
compare with a base.
