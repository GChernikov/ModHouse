# Commands

What each command of `modhouse` is for, what it changes and what it needs, then the
details. What the commands print and how they exit: [Output and exit codes](OUTPUT.md).

## Overview

| Command | What it does | What it changes |
|---|---|---|
| **Schema** | | |
| [`schema dump`](#schema-dump) | write `schema/` and `schema.lock` of a module from a live database | files |
| [`schema refresh`](#schema-refresh) | rewrite `schema/` and `schema.lock` of the modules from their migrations | files; scratch databases |
| **Checks** | | |
| [`lint`](#lint) | check the files of the project against the rules, without a database | nothing |
| [`check`](#check) | run the checks of a pull request: lint, consistency, a fresh install and the tests | scratch databases |
| [`check consistency`](#check-consistency) | prove that the base schema plus the new migrations gives `schema/` | scratch databases |
| [`test`](#test) | run the tests of the modules against an installed database | reads the database; scenarios replace its data |
| **Deployment** | | |
| [`plan`](#plan) | show what `install` would do, without changing anything | nothing |
| [`install`](#install) | install new modules and apply pending migrations to a database | the database |
| [`status`](#status) | show the installed modules and their applied and pending migrations | nothing |
| [`verify`](#verify) | check that every object of `schema/` exists where it should | nothing |
| **Takeover** | | |
| [`adopt`](#adopt) | take over a database that already has the schema of the modules | the state tables; from a previous migrator, the migrations it missed |
| **Rollback** | | |
| [`rollback`](#rollback) | roll back applied migrations on a database where rollback is allowed | the database |
| [`reapply`](#reapply) | run a changed migration again: its Down as applied, then its new Up | the database |
| **Without the migrations of ModHouse** | | |
| [`schema render`](#schema-render) | write `schema/` of modules as one SQL file for this environment | the file |
| [`schema install`](#schema-install) | create `schema/` of modules in an empty database, without state tables | the database |
| **Other** | | |
| [`diff`](#diff) | compare the schemas of two databases | nothing |
| [`version`](#version) | print the version of `modhouse` | nothing |

The flags every command takes: [Global flags](#global-flags).

---

## schema refresh

Rewrite `schema/` and `schema.lock` of the modules from their migrations.

Run it after you write or change a migration, and commit what it writes together with the
migration. You never edit `schema/` by hand.

```
modhouse schema refresh [--module M]... [--base-ref REF] [--format text|json]
```

- **Changes:** the files `schema/` and `schema.lock` of the refreshed modules; scratch
  databases on the server, dropped afterwards.
- **Needs:** `test_environment: true`; permission to create databases; a [base
  revision](#base-revision) with its git history.
- **Exit 2 on:** a base revision that is no base for the branch; a migration whose result
  cannot be written into `schema/`; written files that do not give what the migrations
  give. Nothing is written then.

```bash
modhouse schema refresh
modhouse schema refresh --module shop   # the first time, before schema/ exists
```

| Flag | What it does |
|---|---|
| `--module M` | refresh only these modules (repeatable); needed the first time, when the module has no `schema/` yet |
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |

**Details**

`--module` is repeatable or comma-separated; without it every module with `schema/` is
refreshed. One scratch install serves all of them: `schema/` of `REF` is installed into
a scratch database (it requires `test_environment: true`; usually a local ClickHouse),
the migrations of HEAD are applied, the result is dumped into `schema/` of HEAD, and
`schema.lock` is generated again. The engineer writes only the migration and commits
the refreshed `schema/` and `schema.lock`. The written `schema.lock` records the newest
migration of HEAD (`migration`, [MODULE_FORMAT.md](MODULE_FORMAT.md)).

**Refused before anything is installed** (exit 2, `refresh_refused`):

- `REF` is no base for the migrations of HEAD, in the refreshed modules and their
  dependencies:
    - a module whose `schema.lock` at `REF` records an older `migration` than its newest
      migration at `REF`: deferred base refresh is not supported. Pick an earlier ref. A lock at `REF` that cannot be read is not checked;
    - a migration at `REF` that HEAD does not have: its change would be written into
      `schema/` of HEAD without it. Rebase the branch first.
- A placeholder of a refreshed module where refresh cannot write it back, in the schema
  files and the new migrations the install runs: refresh writes a placeholder back by
  its place, and a column, a query or a name is none
  ([MODULE_FORMAT.md, "Where a placeholder may stand"](MODULE_FORMAT.md#where-a-placeholder-may-stand)).
  Rule `placeholder_place` of `lint` reports it first.
- What refresh cannot write into `schema/`, in the migrations the install runs (those
  `REF` does not have):
    - `CREATE FUNCTION`: a function is global, it would stay on the test server, and a
      fresh install of `schema/` does not create it;
    - with `--module`, a new migration of a module that is installed as a dependency but
      not refreshed, or a statement that changes an object of such a module: its change
      would be in no schema file. Refresh that module too;
    - a statement that changes an object of another database (`ALTER TABLE other.t`,
      `DROP TABLE other.t`; the database variable is the project's): the history follows
      names and would take the change for one of the project's object of that name.

**The scratch install.** Every object is installed, `external` ones included, so that
the dump is complete. The order is C, by the references of the schema files: the locks
of `REF` and HEAD may be missing or stale, and [the proof](SCHEMA_REFRESH.md#the-proof)
checks the result. The scratch database must be empty. Each module gets the objects of
its `schema/`; an object that no `schema/` declares yet (a new migration) goes to the
module whose migrations created it, also when another module has no prefix.

Refresh creates the scratch database `modhouse_scratch_<UTC time>_<random>` (`ON CLUSTER`
in cluster topology) on the configured server and drops it afterwards, within 2
minutes, also after a failure and after Ctrl+C or SIGTERM. It warns of the scratch
databases older than an hour that a killed run left over, and drops none: another run
could use one. It reads `REF` from git (`git archive` of `modules_dir`; a `modules_dir`
absent at `REF` is empty). With `dump.database_var`, that variable is set to the
scratch database during the installs, so that dictionaries resolve their tables and the
dump turns the name back into the variable.

**Output.** Text lists the files per module; JSON is the list of dumps.

How refresh writes the files and proves them: [How schema refresh works](SCHEMA_REFRESH.md).

---

## lint

Check the files of the project against the rules, without a database.

Fast feedback while you edit; `check` runs it first.

```
modhouse lint [--module ...] [--base-ref REF] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** nothing but the files; a [base revision](#base-revision) only for the rules
  that compare with one.
- **Exit 2 on:** a project error or a violation of a rule of level `error`.

```bash
modhouse lint
modhouse lint --module shop --base-ref origin/main
```

| Flag | What it does |
|---|---|
| `--module a,b` | check these modules and their dependencies |
| `--base-ref REF` | also run the rules that compare with REF (`migration_order`) |

**Details**

It runs the project errors and the rules whose level is not `disabled`
([MODULE_FORMAT.md](MODULE_FORMAT.md), [RULES.md](RULES.md)). With `--module`, only the
selected modules and their dependencies.

**`--base-ref REF`** ([Base revision](#base-revision); default `base_ref` of the
configuration) also runs rule `migration_order` against REF: migrations added since REF
must be newer than every migration of the same module at REF. A REF without modules (the
change that adds the first ones) is an empty project: every module is new.

**Output.** A violation of level `warning` is printed with `warning:` before its message
and does not fail: exit 2 only for an `error`. The last line counts both:
`1 error(s), 2 warning(s) in 3 module(s)`. In JSON every violation has `level` (`error`
or `warning`). The output is deterministic: modules in install order (name as
tie-breaker), all violations collected, sorted by file and line.

---

## check

Run the checks of a pull request: lint, consistency, a fresh install and the tests.

Run it before you push and in the CI of every pull request. A step runs only when the
steps before it passed.

```
modhouse check [--base-ref REF] [selection] [--skip-tag T] [--timeout D] [--format text|json]
```

- **Changes:** nothing on the connected database; scratch databases on its server, dropped
  afterwards.
- **Needs:** `test_environment: true`; permission to create databases; a [base
  revision](#base-revision) with its git history; `connection.http_url` when there are
  scenarios.
- **Exit 2 on:** the finding of the step that failed: a rule, an inconsistent schema, a
  failed verification or test.

```bash
modhouse check
modhouse check --base-ref origin/main   # in CI: the base of the pull request
```

| Flag | What it does |
|---|---|
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |
| `--module a,b` | check these modules and their dependencies |
| `--skip-tag T` | leave out the objects tagged T ([Module selection flags](#module-selection-flags)) |
| `--timeout D` | time limit of the tests per module (default 10m) |

**Details**

The checks of a project's CI in one run
([DESIGN.md, "Check zones"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#check-zones),
zone 2). `test_environment` is checked before anything else.

**Steps,** in this order; a step runs only when the steps before it passed, and the
later ones are reported as not run:

1. `lint --base-ref REF`.
2. `check consistency --base-ref REF`: the proof of `schema/`, the comparison `schema
   refresh` ends with.
3. `install` of HEAD into a new scratch database, as `install` does on production:
   plan, state tables, lock, verify. `dump.database_var` is set to the scratch database.
4. `test` on that database, scenarios included. What the contracts read is taken from
   `system.query_log`: a query of a consumer reads only its module and its
   dependencies, and rule `public_tested` runs
   ([TESTS_FORMAT.md, "Consumer contracts"](TESTS_FORMAT.md#consumer-contracts)). This
   needs `SYSTEM FLUSH LOGS` and query logging on the server.

The tests run on a proven schema only, so that a failure names its real cause: a schema
file edited by hand fails `consistency`, not a test.

**Errors.** The error of the run is the error of the step that did not pass: its own
(e.g. `sql_failed` for a migration the server refuses in the upgrade path,
`database_unavailable`), or the verdict of its report (`lint_failed`, `inconsistent`,
`tests_failed`). Its code gives the exit code; 0 when every step passed. An error of the
server with a known code gets a `hint:` line, as with every command.

**Output.** Text: `== <step>: ok | failed | error | not run` and the output of the
step's command; after the install, the settings of the session not of tier Production;
then `all checks passed` or `did not pass: <steps>`. JSON: `{"checks": [{"name",
"status", "error", "lint", "install": {"plan", "settings"}, "tests", "consistency"}]}`,
the report of each step as its command prints it in JSON, empty fields omitted.

---

## check consistency

Prove that the base schema plus the new migrations gives `schema/`.

The second step of `check`, on its own: run it to see only this proof, or to write the
expected results of the tests of new migrations.

```
modhouse check consistency [--base-ref REF] [selection] [--skip-tag T] [--isolated [--parallel N]] [--update] [--format text|json]
```

- **Changes:** scratch databases on the server, dropped afterwards; with `--update`, the
  expected results of the tests of migrations.
- **Needs:** `test_environment: true`; permission to create databases; a [base
  revision](#base-revision) with its git history; `connection.http_url` for the tests of
  migrations.
- **Exit 2 on:** a module whose `schema/` or `schema.lock` differs from what its
  migrations give, or a failed test of a migration.

```bash
modhouse check consistency
modhouse check consistency --isolated --module shop
```

| Flag | What it does |
|---|---|
| `--base-ref REF` | compare with REF instead of `base_ref` of the configuration |
| `--isolated` | check every module in databases of its own, with only its dependencies (slower) |
| `--parallel N` | modules checked at the same time with `--isolated` (default 4) |
| `--update` | write the results of the tests of migrations into their `.csv` |

**Details**

It checks `schema(REF) + migrations(HEAD) == schema(HEAD)`, reported per module. How the
two databases are built and compared, the Down roundtrip and the module a difference is
reported for: [TESTS_FORMAT.md, "check consistency"](TESTS_FORMAT.md#check-consistency).
By default one pair of scratch databases holds the selected modules with their
dependencies; `--isolated` checks every selected module in a pair of its own with only its
dependencies (slower), `--parallel` modules at the same time (default 4). In CI the
history of `REF` needs a full clone. No ModHouse state of the connected database is read
or required.

**It also fails when:**

- `schema.lock` of a module does not match a fresh install of its `schema/`, or is
  missing for a module with `schema/`;
- an object differs and its schema file changed since `REF`. This is one more problem:
  the file does not create what the migrations give, so it was edited without a
  migration. `schema/` is written by `schema refresh`: change the object with a
  migration and run `schema refresh`, or revert the edit. JSON `edited`, object → file.

**Tests of the new migrations** (`tests/migrations/<version>/`,
[TESTS_FORMAT.md](TESTS_FORMAT.md)) run on the upgrade path. They need
`connection.http_url`; `--update` writes their results as `test --update` does
(`modhouse check` has no such flag).

**Exit:** differences exit 2 (`inconsistent`); otherwise a failed test of a migration
exits 2 (`tests_failed`).

**Output.** Text: `<module>: consistent (N object(s)[, M case(s) of tests of migrations passed])`
or the list of problems per module, and `wrote <path>` per file of `--update`. JSON:
`{"unchanged", "modules": [{"name", "diff", "schema_lock", "tests"}], "updated"}`, with
`diff` as in `diff --format json` (upgrade path = source, fresh install = target) and
`tests` as the cases of `test`.

---

## test

Run the tests of the modules against an installed database.

`check` runs them on a fresh install; run `test` on its own on a database you installed,
or with `--no-scenarios` after a deployment.

```
modhouse test [selection] [--skip-tag T] [--no-scenarios] [--update] [--timeout D] [--format text|json]
```

- **Changes:** with scenarios, the data of the connected database: the non-empty MergeTree
  tables of the project are truncated and loaded; with `--update`, the expected results.
- **Needs:** the modules installed; for scenarios `test_environment: true` and
  `connection.http_url`.
- **Exit 2 on:** a failed test.

```bash
modhouse test
modhouse test --no-scenarios   # after a production deployment: reads only
```

| Flag | What it does |
|---|---|
| `--no-scenarios` | run only the checks that read: smoke, contracts, module dependencies |
| `--update` | write the result of each query into its expected `.csv` |
| `--module a,b` | test these modules and their dependencies |
| `--timeout D` | time limit per module (default 10m) |

**Details**

It runs smoke, contracts (by object and the queries of consumers), scenarios and module
dependencies against the connected database; the modules must be installed. Smoke and
contracts run for every selected module, with or without scenarios. `test` reads no
ModHouse state: the schema may have been installed by `modhouse install` or by any other
means. `--timeout` is per module, default 10m.

**Safety.** Scenarios truncate the non-empty MergeTree tables declared by every module
of the project ([TESTS_FORMAT.md, "Lifecycle"](TESTS_FORMAT.md#lifecycle-per-scenario))
and load data. Unless `test_environment: true` ([CONFIG.md](CONFIG.md)), `test` refuses
before touching anything (exit 1) when a selected module has scenarios. The setting is
a statement of whoever configures the environment, which ModHouse cannot check.
`--no-scenarios` runs only the checks that read (smoke, contracts, module
dependencies), e.g. after a production deployment. Scenarios run over
`connection.http_url`; without it `test` refuses the same way (`config_invalid`).

**`--update`** writes the result of each query of `expect/` without an `.error` into its
`.csv`; each query runs twice, and an unstable result is refused
([TESTS_FORMAT.md](TESTS_FORMAT.md), "modhouse test --update"). The text output lists
`wrote <path>` for each file written. Updated snapshots stay within `modules_dir`.

**Exit.** Failures exit 2; skipped cases do not fail the run. Bad test files, no
connection and the scenario guard are errors (exit 1); the report printed up to that
point is kept.

**Output.** Text prints every failed case (`FAIL <module>/<case>` and the failure),
every skipped case (`SKIP <module>/<case>` and the reason),
`<module>: N passed, M failed[, K skipped]` per module and a total. JSON is the report
`{"modules": [{"name", "cases": [{"name", "failure", "skipped"}]}], "updated": [path]}`;
`failure`, `skipped` and `updated` are omitted when empty.

---

## plan

Show what `install` would do, without changing anything.

Read it before a deployment: the order, the migrations to run and the statements that
destroy data.

```
modhouse plan [selection] [--skip-tag T] [--to VERSION | --adopt] [--explain] [--format text|json]
```

- **Changes:** nothing; takes no lock.
- **Needs:** a connection to the database.
- **Exit 2 on:** what would stop `install` before any change: a project error, a database
  not taken over yet, an edited or out-of-order migration; with `--adopt`, a failed
  precondition.

```bash
modhouse plan
modhouse plan --explain --module shop
```

| Flag | What it does |
|---|---|
| `--to VERSION` | plan `install --to VERSION` |
| `--adopt` | plan `adopt` instead of `install` |
| `--explain` | for every object to install, its place in the order and why |

**Details**

`--to VERSION` plans `install --to VERSION`, with its refusals. Adopt preconditions are
evaluated: a failed one is an error (exit 2), passed ones are logged.

**Output:**

- the cluster mode (fresh or managed) and the order of the modules;
- per module: its install state; the number of schema objects before the tail
  (bootstrap; skipped ones counted); the pending migrations;
- for each pending migration, the statements of its Up that destroy data:
  `destructive, line N: DROP TABLE t drops its data`, JSON
  `destructive: [{line, what}]`. This is rule `destructive_change`, which `install`
  does not apply;
- then the tail and its objects ([MODULE_FORMAT.md](MODULE_FORMAT.md), "Order of a fresh
  install");
- with `--adopt`: the rows that would be recorded.

**Applied versions without a file** of an installed module are a warning of `plan`,
`install` and `status`, never a refusal: rolling an application back to its previous
release must stay possible. The two cases are named apart:

- `applied_newer_than_files`: newer than every file of the module, an older release over
  a newer database;
- `applied_file_missing`: missing from the middle of its history, a lost file.

Text: `<module>: warning: applied <version> (<file>) has no file …`; JSON, per module,
`applied_without_file: [{version, file, newer_than_files}]`; both in `messages` too.

**`--explain`** shows, for every module the plan bootstraps, every object of its
`schema.lock`:

- its order class and why, e.g.
  `initiator, fires on kafka_orders (streaming engine Kafka)`,
  `passive, engine ReplicatedMergeTree is passive`. The class is computed from
  the locks of the project with the `graph` config ([CONFIG.md](CONFIG.md)); a class
  that differs from the lock says so (run `schema refresh`);
- its references (`after`);
- its position — `<n>` in its module, `tail <n>` or `skipped` — with the reason:
  `passive: before the triggers of the module`, `trigger: …`,
  `initiator: flows start after every module is built`,
  `references <objects> of the tail`, `tag external`, `references skipped <object>`.

---

## install

Install new modules and apply pending migrations to a database.

The one command of a deployment job. A fresh database is installed from `schema/`; an
installed one gets its pending migrations. Then the result is verified.

```
modhouse install [selection] [--skip-tag T] [--to VERSION] [--dry-run [--show-values]] [--no-verify] [--allow-out-of-order] [--no-lock] [--format text|json]
```

- **Changes:** the database: its objects and the state tables; takes the lock.
- **Needs:** the privileges of the statements to run (checked before anything is applied).
- **Exit 2 on:** a project error; a database not taken over yet (`adopt`); an edited or
  out-of-order migration; existing objects that differ from `schema.lock`; a failed
  verification.

```bash
modhouse plan      # read it first
modhouse install
modhouse install --dry-run   # print the statements only
```

| Flag | What it does |
|---|---|
| `--module a,b` | install these modules and their dependencies |
| `--to VERSION` | stop at VERSION; the later migrations stay pending |
| `--dry-run` | print the statements, execute and record nothing (`--show-values` with the values of variables) |
| `--no-verify` | skip the verification afterwards |
| `--allow-out-of-order` | apply a migration older than the latest applied one (development databases) |
| `--no-lock` | do not take the lock |
| `--skip-tag T` | leave out the objects tagged T |

**Details**

**Steps,** in this order:

1. **Project errors** ([RULES.md](RULES.md)) of the selected modules: one stops the run
   before any change (exit 2). The rules do not run: they never stop a deployment.
   `plan`, `adopt` and `reapply` check the same.
2. **Variables** of the selected modules are checked against `vars`.
3. **Mode.** When the database has no state tables but objects of `schema/` exist:
    - with `adopt.auto: true` ([CONFIG.md](CONFIG.md)), **auto-adopt**: the
      preconditions, then as `adopt`, then on to step 5. A deployment through a container
      entrypoint takes a database over without a manual step;
    - otherwise the run stops (exit 2) and suggests `adopt`.
4. **Preflight**, when the plan is not empty and not `--dry-run`, before the lock and
   before anything is applied. Every problem is listed; exit 1. It refuses:
    - ClickHouse Cloud (`cloud_mode = 1`); a database with engine `Replicated` outside
      `topology.mode: replicated`; that mode on a database of another engine;
    - in replicated mode ([CONFIG.md, "Replicated mode"](CONFIG.md#replicated-mode)):
      a refreshable view without `APPEND` in a database of more than one shard
      (`system.clusters`, the cluster named after the database); a refreshable view when
      Keeper lacks the feature flag `create_if_not_exists`
      (`system.zookeeper_connection.enabled_feature_flags`); a `Replicated*MergeTree`
      with Keeper arguments while `database_replicated_allow_replicated_engine_arguments`
      is 0, unless `connection.settings` sets it. Tables of an engine that does not
      replicate (`system.table_engines`: a sorting key, no replication) are only the
      warning `engine_not_replicated`. A read of every replica skips an unreachable one;
    - a macro the run needs that is missing on a replica (`clusterAllReplicas(<cluster>,
      system.macros)`; the server itself in single topology). Checked are the macros in
      the string arguments of `ENGINE = …(…)` and in `ON CLUSTER` of the statements to
      run, and in the state engine; the server fills in `{database}`, `{table}` and
      `{uuid}`;
    - when a `CREATE` to run has a `Replicated*MergeTree` without its Keeper path and
      replica name: `default_replica_path` or `default_replica_name` that differ between
      replicas (`clusterAllReplicas(<cluster>, system.server_settings)`); their macros are
      checked as above;
    - missing grants, by `CHECK GRANT` (skipped on a server without it): `CREATE TABLE`,
      `SELECT`, `INSERT` on the state tables; `CREATE TABLE`, `SELECT`, `INSERT`,
      `ALTER UPDATE`, `ALTER DELETE` on the lock table, when locking; for each statement
      to run, `CREATE TABLE | VIEW | DICTIONARY`, `DROP …` or `INSERT` on its object.
      `ALTER` is not checked: its privileges are per action;
    - a missing object of another database that a module to bootstrap references
      (`schema.lock`, `after: {db.name: …}`).

    `rollback` and `reapply` run the same preflight on the statements they execute.

    **The facts of the server** are read once, before that, by every operation with a
    database: the version, the database engine, the settings the server knows,
    `cloud_mode`; in cluster topology also `system.macros` (to expand macros anywhere in
    the name of `topology.cluster`) and `system.clusters`. A server older than the oldest
    supported release, 25.5, is refused (exit 1); a release outside the tested matrix is
    a warning. A cluster that does not exist fails (exit 1). A module whose `schema.lock`
    was written by another major version of ClickHouse is a warning. A user without
    access to those tables gets an error that names the grants to add.
5. **Before any change**, every object that already exists in a module to bootstrap
   (one with schema files, on a managed database) is compared with its `schema.lock`
   entry, as `adopt` does. A difference stops the run with the diff (exit 2): the
   bootstrap records the migrations without running them. When the journal holds an
   installed module that has no files, the error names it as a likely rename. A fresh
   database has nothing to compare; what an interrupted bootstrap created matches the
   lock; a module removed on purpose stops nothing.

    **Then, per module in order:**
    - not installed: **bootstrap** — its passive objects and triggers in the order of
      `schema.lock`, by levels of the graph, `install.parallel` at a time
      ([DESIGN.md, "Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)),
      and the migrations its `schema.lock` includes (up to its `migration`) recorded as
      applied;
    - installed: its pending migrations are applied.

    **The tail** of the run follows: the initiators of the bootstrapped modules and what
    references them; then the bootstrapped modules are recorded installed
    ([MODULE_FORMAT.md, "Order of a fresh install"](MODULE_FORMAT.md)). A run that fails
    before that leaves them not installed, and a re-run completes them. Last, the
    migrations of the bootstrapped modules after the `migration` of their `schema.lock`
    (`schema refresh` not run, rule `schema_lock_current`) are applied, module by module,
    as on a database that has the modules: never recorded without running. A failure
    leaves them pending, and a re-run applies them. This avoids recording unexecuted
    migrations; it is not support for deploying an arbitrary stale schema. The tail
    may already have started data flows, and dependent schema files may require a
    change that the stale lock does not include. A plan that would execute a
    dependent module's migrations before the deferred migrations of its dependency
    is refused. The text plan and dry run show deferred migrations after the tail.
    Refresh and check the project before deployment.

    A pending migration older than the latest applied one of its module stops the run
    (exit 2), unless `--allow-out-of-order` (development databases only). So does an
    applied migration whose statements changed (exit 2): fix it with `reapply` where
    rollback is allowed, otherwise with a new migration. A cosmetic edit (comments,
    whitespace, the markers) is not a change.
6. **Verification** after applying, unless `--no-verify`, also after a run that had
   nothing to apply: it is one catalog query and catches objects dropped by hand. A
   failure exits 2, after the plan was applied. In cluster topology it reads
   `clusterAllReplicas(<cluster>, system.tables)`: the user needs the privileges for that
   table function, and every replica must be reachable.

**`--to VERSION`** applies the pending migrations of the selected modules (dependencies
included) up to and including VERSION, in the usual order; the later ones stay pending
and are not out of order. It serves staged rollouts from one release, bisecting a
failure and rehearsals of a takeover. Versions are unique in the project; with
timestamps as versions, this is the history of every module as of VERSION, and
`--module` narrows it. It only goes forward: on a staging database, `rollback --to`
goes back. Refused before any change:

- VERSION is no migration of a selected module (`usage`);
- `target_refused`: the database is not managed (a first install and an adopt install
  the last version of the schema); a selected module is not installed (for `--module`,
  the error names the installed ones); or VERSION and a newer version of its module are
  applied (the database is past the target).

A target already reached is a no-op. While migrations after VERSION stay pending, the
verification checks where the present objects are, but not that every object exists:
those migrations may create the missing ones. Where an object should be is taken from
its schema file, as written for the last version
([research/GUESSES.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/GUESSES.md)).
The result says so: `partly_verified`, JSON `partly_verified: true`. The plan has `to`
and, per module, `after_target` (the pending migrations left); the text says
`after VERSION: <n> migration(s) stay pending`.

**`--dry-run`** prints the statements that would be executed; nothing is executed or
recorded. The values of variables are printed as their placeholders
([MODULE_FORMAT.md, "SQL file processing"](MODULE_FORMAT.md#sql-file-processing));
`--show-values` prints the values. The same holds for `rollback` and `reapply`.

**The lock** (`lock.enabled`, default `true`) is KeeperMap on a cluster and generations
of a table on a single server; `--no-lock` skips it for one run. Its protocol is in
[STATE_TABLES.md](STATE_TABLES.md). A run that waited for the lock plans again and exits
0 when nothing is left.

---

## status

Show the installed modules and their applied and pending migrations.

What a database has: also edited migrations and applied ones without a file. Its JSON is
meant for tools, such as an admin API.

```
modhouse status [selection] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** a connection; works on a database ModHouse never installed.

```bash
modhouse status
modhouse status --format json
```

| Flag | What it does |
|---|---|
| `--module a,b` | only these modules and their dependencies |

**Details**

Per module:

- installed or not;
- the applied versions, each with its latest event (`action`, `event_at`, `applied_by`,
  `tool_version`, `run_id`);
- the pending migrations, with the last `failed` / `unknown` / `rollback` event; the
  text names the run of a `failed` or `unknown` one;
- the applied migrations whose file checksum changed;
- the migrations recorded in the database but missing in files.

It is read-only and works on a database without state tables (`mode: fresh`).
`--format json` is meant for tools, e.g. an admin API listing migrations:
`{mode, modules: [{name, installed, applied: [{version, file, event: {action, event_at, applied_by, tool_version, run_id, error}, edited, missing_file, newer_than_files}], pending: [{version, path, event}]}]}`.
Version 0 (the bootstrap marker) is not listed in `applied`; `installed` reflects it.

---

## verify

Check that every object of `schema/` exists where it should.

`install` and `adopt` run it at the end; run it on its own to find an object dropped by
hand or missing on a replica.

```
modhouse verify [selection] [--skip-tag T] [--format text|json]
```

- **Changes:** nothing.
- **Needs:** a connection; in a cluster, every replica reachable.
- **Exit 2 on:** a missing object or one on the wrong replicas.

```bash
modhouse verify
```

| Flag | What it does |
|---|---|
| `--module a,b` | only these modules and their dependencies |
| `--skip-tag T` | leave out the objects tagged T |

**Details**

Missing objects and replica placement (all replicas; exactly one replica of the
cluster for RMVs and objects with `replicas: one` in `objects` of their module; one
replica of every shard with `replicas: one_per_shard`). Differences → exit 2.

---

## schema dump

Write `schema/` and `schema.lock` of a module from a live database.

Use it to describe a live schema, copy it to a new environment, or prepare a database
for adoption. It writes supported environment-specific values as variables, keeps the
placeholders of the previous files and reports what the target needs. See [Portable schema export](../guides/PORTABLE_SCHEMA.md).
If you adopt the database, subsequent schema changes go through migrations and
`schema refresh`.

```
modhouse schema dump --module M [--objects PATTERN] [--out DIR] [--format text|json]
```

- **Changes:** the files `schema/` and `schema.lock` of the module: a full dump removes
  the schema files of objects that are gone.
- **Needs:** a connection to the database to describe, which **nothing changes meanwhile**.

```bash
modhouse schema dump --module shop
modhouse schema dump --module shop --objects 'orders*'
```

| Flag | What it does |
|---|---|
| `--module M` | the module to write (required) |
| `--objects PATTERN` | only the objects matching these glob patterns; other files kept |
| `--out DIR` | write into DIR instead of `schema/` of the module, and `schema.lock` and `data/` next to DIR |
| `--portable` | what every dump does, kept for scripts that give it; `--portable=false` is refused (`usage`): a dump without it would lose the variables of the previous files |

**Details**

**A database at rest.** The catalog, the journal and the files are read one after the
other, with no snapshot: no migration, other DDL or refresh of another dump may run
until the dump is done. A dump does not notice one that did. In CI, build the reference
database for the dump alone.

**Files.** One file per object, `<name>.sql`. An object keeps the file it has in the
module, in whatever folder; a new one goes to the root of the output directory. The
default output is `modules_dir/M/schema`. `schema.lock` of the module, with each
object's `file`, is written next to the output directory (`--out DIR` →
`DIR/../schema.lock`).

A full dump removes the `.sql` files under the output directory and its
subfolders (folders left empty are removed), so dropped objects disappear. With
`--objects` the other files are kept and the objects are merged into the existing
`schema.lock`.

**Writing.** The new files are first written next to the old ones, in `.modhouse-dump/`,
then renamed into place: the old `schema.lock` and directory away, the new directory,
the new `schema.lock` last. An error puts the old ones back. These are several renames,
not a transaction: a process killed between them leaves the old files in
`.modhouse-dump/old`, and every command then refuses the module (`project_invalid`)
until you move them back, or check the new ones, and delete `.modhouse-dump`. `data/` is
replaced with them when the module has or had initial data. The
directory belongs to the dump that created it: a second one into the same module is
refused and changes nothing (`project_invalid`); so is the next one after a kill before
the first rename, when the module is whole and you delete the directory. Read the
module (copy, commit, install it) after the dump, not while it writes. `schema refresh`
writes the same way.

**The migration boundary.** `migration` of `schema.lock` says which migrations the files
include, and an install records these as applied without running them. The catalog
does not show it, so a dump of a module with migration files takes it from one
authority: the newest applied migration, when every one before it is applied too. A
module without migrations gets no `migration`.

- A module the database has installed: its journal (`modhouse_versions`), with the
  checksums of the files. `adopt.previous` is not read: a migration rolled back since is
  not applied, whatever the previous migrator remembers.
- A module not installed yet: the previous migrator (`adopt.previous`). It tells names
  only: an edit of a migration it applied is not noticed.

Refused (exit 2, `dump_refused`, nothing written):

- neither tells, the install or adoption of the module was interrupted, a migration is
  missing in between, or the previous migrator applied a part of a squashed one;
- an applied migration whose file was edited since (a cosmetic edit is none, as in
  [`install`](#install)), is newer than every file, has no checksum in the journal, or
  failed and may have changed a part of the schema;
- `--objects` when the database and the `schema.lock` to merge into are at different
  migrations, or there is no lock: a part of the files would have the effect of
  migrations the lock does not claim. Dump the whole module;
- an object of the module matches `dump.exclude`: the migration that creates it would be
  recorded and the object never created.

The journal says what ran, not what the database is: a DDL run by hand is dumped with
the rest.

The generated SQL stays inside the selected schema directory. The directory and its
adjacent `schema.lock` must be ordinary paths rather than symbolic links.

**What is dumped.** Objects of other modules (the inventory), the state tables and
`.inner*` tables are skipped, and so are objects without the module's `prefix` when it
has one, and objects matching `dump.exclude` ([CONFIG.md](CONFIG.md)): the journal of
another migrator, say. Only a module without migrations can exclude. An excluded object
leaves a full dump full: its file, as that of a dropped object, is removed; an object kept that references an excluded one is refused
(exit 2, `dump_refused`). The inventory is `schema/` of the other modules, so tables created by the
migrations of a migration-only module, or by another tool, are taken as well: use a
prefix or `--objects` (comma-separated glob patterns) to exclude them.

**Object kind** (`schema.lock`, [MODULE_FORMAT.md](MODULE_FORMAT.md)) is what the server
says: `dict` (created by `CREATE DICTIONARY`), `view`, `rmv` (materialized view with
`REFRESH`), `mv`, `table` (also a table with the `Dictionary` engine), `other` (any other
kind).

**Built-in transforms,** in order:

1. A literal `${` in the DDL is escaped as `$${`, so that it survives variable
   substitution.
2. Inside string literals, `\n` is unescaped: ClickHouse prints multi-line dictionary
   queries with `\n` escapes. The value is the same; an escaped backslash `\\n` is kept.
3. The dumped database is stripped outside string literals where it qualifies an object
   of that database, on the tokens, as canonical DDL does ([TESTS_FORMAT.md](TESTS_FORMAT.md)):
    - `db.x` of a column `x` of a Nested `db`, or of a table alias named like the
      database, stays; other databases may be referenced on purpose;
    - before a call (a parameterised view) it becomes `${<dump.database_var>}`, and is
      kept without it;
    - inside literals — dictionary `DB '...'`, qualified names in dictionary queries, a
      literal equal to the database name inside a dictionary query, e.g.
      `WHERE database = ''db''` — the database name is replaced by
      `${<dump.database_var>}` when configured and kept otherwise. It must not be
      stripped there: a dictionary query does not resolve unqualified names in its `DB`.
4. `CREATE TABLE | DICTIONARY | MATERIALIZED VIEW` → add `IF NOT EXISTS`;
   `CREATE VIEW` → `CREATE OR REPLACE VIEW`.
5. Add `ON CLUSTER '<cluster>'` in cluster topology, except for objects allowed
   `on_cluster` (RMVs, `objects` of the module).
6. Remove `DEFINER = ... SQL SECURITY DEFINER`.
7. The path and replica arguments of replicated engines:
    - as the statement that defined the object wrote them, when there is one (schema
      refresh): left out when it left them out (`Engine('p', 'r')` → `Engine`,
      `Engine('p', 'r', v)` → `Engine(v)`);
    - otherwise by `dump.replicated_args`: `omit` leaves out the arguments equal to the
      server's `default_replica_path` / `default_replica_name` (`{database}` and
      `{table}` in them expanded), a template replaces them;
    - when unset or not equal, they are kept as reported, with the database name in the
      path turned back into `{database}`: ClickHouse keeps macros such as `{uuid}`,
      `{shard}`, `{replica}` but expands `{database}`.

    Other engine arguments are kept.

`schema refresh` writes files from the history of each object
instead ([How schema refresh works](SCHEMA_REFRESH.md)); it uses these transforms only
for an object whose definition is not one statement, and writes no variable of its own.

**Initial data.** The rows of the tables that `module.yaml` declares `initial_data` for are
written into `data/` ([MODULE_FORMAT.md, "Initial data"](MODULE_FORMAT.md#initial-data)): what
is supported, the limits and the refusals (`dump_refused`) are there. The output names
the tables and the numbers of rows, never a value. In cluster topology every replica must
answer and have the same rows; the dump waits up to a minute for replication.

### Portable dump

The dump is a module another environment can install as it is, with
its own values in `vars` (`install`): the places of each object that name the
environment ([MODULE_FORMAT.md, "Where a placeholder may stand"](MODULE_FORMAT.md#where-a-placeholder-may-stand))
are written as placeholders, by their place, never by their value:

- **a value the server hides** (`'[HIDDEN]'`: a password of a dictionary `SOURCE`, a
  Kafka SASL password, the secret of S3, the password of MySQL or PostgreSQL) becomes a
  variable **without a value**: the operator of the target environment gives it;
- **a URL** (the URL argument of `URL`, `S3`, `S3Queue`, `HDFS`; the `URL` of a
  dictionary `SOURCE`) becomes a variable **without a value** too: its credentials or its
  query may hold a secret (a token) that releases before 26.3 show;
- **the address of a service** (`kafka_broker_list`, `rabbitmq_host_port`, `nats_url`;
  the address argument of `Kafka`, `MySQL`, `PostgreSQL`; the `HOST` of a dictionary
  `SOURCE`) becomes a variable with the value of the dumped database;
- the database of an object of the database, by `dump.database_var` as above;
- **the database of another server** that has the name of the dumped one (the `DB` of a
  `CLICKHOUSE` source whose `HOST` is no loopback) becomes a variable of its own, with
  its value: `${<dump.database_var>}` means a database of this server only. A `HOST` that
  is this server by another name is told by the server, which then has the source as a
  dependency of the dictionary. When the server does not say so, the dump does not guess:
  you give the variable the name that is right for the address.

The variable is named after the object and the place, upper-cased, every other
character an underscore: `DICT_CUSTOMERS_SOURCE_PASSWORD`,
`KAFKA_ORDERS_KAFKA_BROKER_LIST`; two places of one name get `_2`, `_3`. The lock entry
has the same placeholders, except where the server hides the whole value (a password):
there it keeps `'[HIDDEN]'`, so that comparing needs no secret. A URL in the lock is its
placeholder: `adopt` and `CheckSchemaLock` compare the URL it gives, query included,
the password of its userinfo hidden on both sides ([TESTS_FORMAT.md](TESTS_FORMAT.md),
"Canonical DDL"), and need its variable. A `${` in a value the server shows is its text,
not a placeholder: a URL holding one is still a required variable.

**Refused** (exit 2, `dump_refused`, nothing written):

- an object whose file would still hold a value the server hides at no place the dump
  makes a variable, as the argument of a call of a parameterised view on 26.11+:
  installed, it would pass `'[HIDDEN]'`. Write that SQL by hand;
- without `dump.database_var`, an object whose file would name the dumped database where
  the dump writes the database variable (a dictionary `DB` or `QUERY`,
  `dictGet('db.d', …)`, a call `db.pv(…)`): installed elsewhere, it would read the
  source database. The error lists the objects; set `dump.database_var`;
- the query of a dictionary on another server, or a call of `remote()` with an address
  that is no loopback, names a database with the name of the dumped one: no variable may
  stand there.

**Previous files.** When the module already has a schema file of an object, the
placeholders of that file are kept, by the address of their place
([MODULE_FORMAT.md, "Where a placeholder may stand"](MODULE_FORMAT.md#where-a-placeholder-may-stand)),
never by value:

- a place that is one variable (`'${KAFKA_BROKERS}'`) keeps it; the live value is its
  value in the dumped environment, and the output lists the kept name instead of a
  generated one. A generated name never takes one the schema files use; one that only `vars`
  define is taken, so that a dump into an empty module fits the values of an earlier one;
- a place that is an expression (`'${TOPIC_PREFIX}orders'`) must give the live value
  with the values of `vars` of this run; otherwise, or when its variable is not
  defined, the dump is refused with the object and the addresses (exit 2,
  `dump_refused`, nothing written): change the file or the value;
- one variable has one value: when the live values at two places of it differ (one was
  altered), or differ from the value of `vars` its expressions were checked with, the
  dump is refused with both places. So it is when the variable stands alone at a place of
  an object this dump does not write, of another module or left by `--objects`, and that
  object has another value (its expressions are not checked). Two variables of equal
  values stay two;
- `${<dump.database_var>}` as the `DB` of a source on another server is refused, when that
  database has the name of the dumped one: give it a variable of its own;
- a literal of the previous file is not kept: a handwritten file writes
  the values of the environment too. The place gets its variable as in a first dump;
- a kept placeholder whose place the server no longer shows is dropped for a setting or
  a TTL (`RESET SETTING`, `REMOVE TTL`), and refused for another place;
- a placeholder elsewhere in the previous file (a comment, the query of a view) is not
  put back: the output lists every variable that lost a place as **dropped**.

The catalog alone cannot tell `${N}` from `${M}` of equal values, follow a `RENAME` or
see what a `CREATE … AS` copied: the schema file is the authority on which variable a
place has, and a renamed object starts as a new one.

The output then lists:

- the variables, for `vars` of `modhouse.yaml`: an address with its value, a hidden
  value `required`;
- what the target environment must have, which the dump keeps as written: the cluster of
  a `Distributed` table, a storage policy other than `default`, a named collection;
- **check by hand**: an object whose engine or dictionary source the dump does not know
  (not local, not one of the list): it may name the environment in places the dump left
  as they are;
- **kept as written**, with the values of the source: the topics, the consumer group and
  the user of a `Kafka` table, the user of a dictionary `SOURCE`, a string that holds
  the name of the dumped database where the dump does not interpret it (`text`);
- a table with a column of type `Nested` needs `flatten_nested = 0` where it is
  installed (the server shows `Nested` only for a table created so; with the default 1
  the same text creates arrays): listed as the dependency `setting flatten_nested = 0`.
  Give it in `connection.settings`.

Not done: a value in a free text (a comment, the query of a view) is not replaced; a
user name, a topic or a group stays as written; on a cluster the dump reads the catalog
of the server it is connected to. JSON: `portable` of the result, with `variables`
(`name`, `object`, `place`, `value`, `required`), `dependencies` (`kind`, `name`,
`object`), `unclassified` (`object`, `engine`), `kept` (`object`, `place`, `value`) and
`dropped` (`name`, `object`).

---

## schema render

Write `schema/` of modules as one SQL file for this environment, without changing the database.

Use it when something else than ModHouse creates the database: a script, another
migrator, a container image. The file is made for one environment and one database, from
the same `schema/` and `schema.lock` an install uses: do not edit or commit it. See
[Use with an external migrator](../guides/EXTERNAL_MIGRATOR.md).

```
modhouse schema render --module M --out FILE.sql [--format text|json]
```

- **Changes:** FILE, readable by its owner only; the previous one is replaced once the
  new one is whole. **It holds the values of the variables, secrets too.**
- **Needs:** a connection to the target database, which it only reads.
- **Exit 2 on:** files and values that do not give the whole schema
  (`artifact_refused`); project errors; what the server lacks (`server_setup`). Nothing
  is written then.

```bash
modhouse schema render --module shop --out /run/secrets/shop.sql
```

| Flag | What it does |
|---|---|
| `--module a,b` | these modules and their dependencies (required) |
| `--out FILE` | the file to write: `.sql`, in an existing directory, not in `schema/`, `migrations/` or `tests/` of a module (required) |

**Details**

**The file** is `USE` of the target database, `SET` of the settings the statements need
(those of the connection and `connection.settings`, the output mode of distributed DDL on a cluster), then
the statements a fresh [`install`](#install) would run, in its order, one by one: the
modules by their dependencies, the passive objects of each before its views, the objects
that start to read or write on their own last. The same files, values and server give
the same bytes. No migration, state table or data is in it: a module with
[initial data](MODULE_FORMAT.md#initial-data) is refused, use `schema install`.

**Running it.** Every statement in order, in **one session**, stopping at the first
error, as `clickhouse-client --multiquery < FILE.sql` does. An executor that opens a
session per statement (HTTP without `session_id`) loses the database and the settings,
and is not supported. The file does not check the database: it must be new and used by
nobody else, as the statements have `IF NOT EXISTS`, which passes over an object that is
already there and wrong.

**Refused** (`artifact_refused`, with every reason):

- a module without `schema.lock`, or with migrations its lock does not include: nothing
  here runs a migration. Run `schema refresh` first;
- an object that references one no selected module has;
- a schema file that holds `'[HIDDEN]'`, a statement that is not the `CREATE` of its
  object, or a value that changes the statements when it is written into them;
- `dump.database_var` with another value than the database of the connection;
- columns of type `Nested` and `flatten_nested` 1 in the session: the server would
  create arrays.

JSON: `file`, `database`, `modules`, `objects`, `statements` and the names of the
`settings`; never a value. `${…}` without a value is an error that names the variable.

---

## schema install

Create `schema/` of modules in an empty database, without state tables or migrations.

Use it when the migrations are run by another tool and only the first install should be
fast: the scheduler, the order and the checks are those of [`install`](#install), with
no state tables, no lock and no journal of ModHouse. The journal of that tool can come
along as [initial data](MODULE_FORMAT.md#initial-data). See [Use with an external migrator](../guides/EXTERNAL_MIGRATOR.md).

```
modhouse schema install --module M [--format text|json]
```

- **Changes:** the database: every object of the modules is created, the rows of the tables
  with initial data are inserted.
- **Needs:** an existing **empty** database that nothing else uses until you are done;
  the grants of the statements and `SHOW TABLES`; `INSERT` and `SELECT` on the tables
  with initial data.
- **Exit 2 on:** a database that is not empty (`target_not_empty`); files and values that
  do not give the whole schema (`artifact_refused`, as [`schema render`](#schema-render)),
  or whose initial data is not that of `schema.lock`;
  what the server lacks (`server_setup`). Nothing is changed then.

```bash
modhouse schema install --module shop --format json
```

| Flag | What it does |
|---|---|
| `--module a,b` | these modules and their dependencies (required) |

**Details**

**Empty** means no table, view or dictionary, no detached table and no state table, on
every replica in cluster topology, where the database must exist on each of them. Every
replica `system.clusters` names must answer, also in a Replicated database and whatever
`skip_unavailable_shards` says: one that does not is an error. An
object equal to the one to create is refused too: the command is for a new database
and is never repeated on one it touched.

**No lock.** Two runs at once, or another tool creating objects meanwhile, are not
supported and not always noticed. Give the run a database of its own, or hold your own
lock from before it until your migrator has recorded its baseline.

**Parallelism** is `install.parallel` ([CONFIG.md](CONFIG.md)), as in `install`.

**Afterwards** every object is checked to be where it should, compared with `schema.lock`
(with the values of this environment), and the database to have, on every replica, no
other object and the same definitions.

**Initial data** is restored last, when the schema is proven. The files, their digests and
limits, the engines, the shards and the references are checked before anything is
created. The rows are inserted once; then every replica is read,
for up to a minute until replication is done, and must have exactly the rows of the file.
Anything else is `incomplete`: a refused insert (`sql_failed`; the message leaves out
what the server says, which quotes the rows) and other rows than those of the file
(`verify_failed`). Rows are not written into the log of ModHouse or the query log.
ClickHouse 25.5 reads a time before 1970 with a fraction of a second wrong: the comparison
finds such a row.

**After an error**, look at `result` of the JSON document:

| `ok` | `result` | The database |
|---|---|---|
| `true` | `outcome: installed` | has the schema of `schema.lock` and the initial data |
| `false` | `null` | was not changed |
| `false` | `outcome: incomplete` | may have some of the objects: create it anew |

ModHouse drops nothing. Never take a failed run for a schema to migrate on.

JSON: `database`, `outcome`, `modules`, `objects`, and `initial_data` with the `object` and
the `rows` of each table, when there are any.

---

## adopt

Take over a database that already has the schema of the modules.

Run it once per environment when you move to ModHouse; afterwards `install` manages the
database. With `adopt.auto: true`, `install` does it itself.

```
modhouse adopt [selection] [--skip-tag T] [--no-verify] [--no-lock] [--format text|json]
```

- **Changes:** the state tables, where the migrations are recorded as applied; the objects
  are left as they are. Coming from a previous migrator, the migrations it had not applied
  are run. Takes the lock.
- **Needs:** the objects of `schema/` in the database and equal to `schema.lock` (coming
  from a previous migrator: once the migrations it had not applied have run); the
  preconditions of `adopt` in the configuration.
- **Exit 2 on:** a failed precondition; a missing or different object; a module already
  installed.

```bash
modhouse plan --adopt
modhouse adopt
```

| Flag | What it does |
|---|---|
| `--module a,b` | adopt these modules and their dependencies |
| `--no-verify` | skip the verification afterwards |
| `--no-lock` | do not take the lock |
| `--skip-tag T` | leave out the objects tagged T |

**Details**

**Steps,** in this order:

1. A selected module that is already installed is refused (`adopt_refused`, exit 2).
2. **Preconditions:** each `adopt.preconditions[].query` must return true; a failure
   exits 2 with the name of the precondition.
3. **Every object** of `schema/` of the selected modules must exist and **match
   `schema.lock`** of its module (canonical DDL, [MODULE_FORMAT.md](MODULE_FORMAT.md)).
   Missing objects exit 2 with the list; a mismatch exits 2 with a diff per object. A
   module without `schema/` cannot be adopted, it has nothing to compare with
   (`adopt_refused`, exit 2). An empty module (no schema or migrations) is adopted
   along: it has nothing to compare and needs no `schema.lock`.
4. The state tables are created; `adopt` events are written for every migration
   version, then version 0 last.
5. The schema objects are not touched. Then the verification, unless `--no-verify`.

`modhouse plan --adopt` shows the same without changes. `install` performs the same
steps by itself when `adopt.auto: true`.

**From a previous migrator** (`adopt.previous`, [CONFIG.md](CONFIG.md)) the database
may be at any migration of that migrator, not only at the head of `schema/`. The query
returns the names it applied. A migration whose aliases
([MODULE_FORMAT.md, "Aliases"](MODULE_FORMAT.md#aliases)) are all among them is *done*;
some of the aliases of a squash but not all exit 2 before any change.

- **Before any change** (exit 2, nothing created): every name the query returns must be
  the alias of a migration of the project, of any module, selected or not; otherwise a
  migration of the previous migrator would be lost. In each module the done migrations
  must come first in version order: a done one after one that is not is a gap the
  previous migrator left.
- A module whose migrations are all done is checked as in step 3, before any change.
- In a module with migrations left, step 3 is skipped. The done ones are recorded
  (`adopt` with `alias`), the others executed (`executed`) in order; then every object
  of the module must exist and match `schema.lock`, and only then is version 0
  recorded. On a difference (exit 2 with the diff) the module stays not installed and
  its events stay recorded: the next run executes nothing again and compares again.
- An adopt that stopped half-way (the module has `adopt` events but no version 0) is
  completed by the next `install`: the migrations recorded are kept, the rest as above.
- In a managed database that was adopted, a module not installed whose migrations the
  previous migrator applied (one not selected at the time) is adopted the same way,
  never bootstrapped: with `adopt.auto`; otherwise exit 2, suggesting `adopt --module`.
- Afterwards the previous migrator must not run on the database again: it does not see
  what ModHouse executes.

---

## rollback

Roll back applied migrations on a database where rollback is allowed.

For a staging or development database: runs the Down of each migration, newest first.
Production is fixed with a new migration instead.

```
modhouse rollback [--to VERSION] [--module a,b] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

- **Changes:** the database: the Down sections run, the versions become pending; takes the
  lock.
- **Needs:** `allow_rollback: true`; a Down section in every migration to roll back.
- **Exit 2 on:** a migration to roll back without a Down.

```bash
modhouse rollback                              # the latest applied migration
modhouse rollback --to 20260101000000 --dry-run
```

| Flag | What it does |
|---|---|
| `--to VERSION` | roll back every applied version newer than VERSION |
| `--module a,b` | only these modules and the modules that depend on them |
| `--dry-run` | print what would run (`--show-values` with the values) |
| `--no-lock` | do not take the lock |

**Details**

**What is rolled back:**

- with `--to VERSION`, **every applied version newer than VERSION**, newest first;
  VERSION stays applied, as with `goose down-to` and `install --to`. Versions are unique
  in the project; with timestamps as versions, this is the history of every module as
  of VERSION. VERSION must be a migration of the selected modules, applied or with a
  file (`usage` otherwise); nothing newer applied is a no-op. It does not apply what is
  pending below VERSION: that is `install --to VERSION`;
- without `--to`, the most recently applied migration, as `goose down`: the latest
  applying event. A bootstrap records its migrations at one time; the highest version
  among them is the latest.

**Modules:** every module of the journal. `--module a,b` selects these **and the modules
that depend on them**, the reverse of `install`, which adds the dependencies: a
dependent's newer migration may use what is rolled back.

**How:** it runs the `Down` section of each migration **as applied** (`content` in
`modhouse_versions`) and writes a `rollback` event per version
([STATE_TABLES.md](STATE_TABLES.md)); rows are never deleted. Afterwards the versions are
pending again, and `install` applies them again.

**Refused:**

- a migration without a `Down` section, or a version recorded by `bootstrap` / `adopt`,
  whose content has no Down: the rollback stops before anything is executed (exit 2)
  and lists the versions;
- without `allow_rollback: true` ([CONFIG.md](CONFIG.md)): exit 1.

An admin API whose "down" endpoint takes the version to revert passes the version
applied before it ([MIGRATING.md](../guides/MIGRATING.md#from-another-migration-tool);
`status --format json` lists the applied versions).

---

## reapply

Run a changed migration again: its Down as applied, then its new Up.

For a migration fixed after it was applied on a staging database. Newer migrations stay
applied.

```
modhouse reapply VERSION [--module M] [--dry-run [--show-values]] [--no-lock] [--format text|json]
```

- **Changes:** the database: one migration; takes the lock.
- **Needs:** `allow_rollback: true`; the statements of the migration changed.
- **Exit 2 on:** a migration whose statements did not change.

```bash
modhouse reapply 20260102000000 --dry-run
```

| Flag | What it does |
|---|---|
| `--module M` | the module of VERSION, as a cross-check |
| `--dry-run` | print what would run (`--show-values` with the values) |
| `--no-lock` | do not take the lock |

**Details**

It runs `Down` of VERSION as applied (`content`), then `Up` of the current file, and
writes a `reapply` event with the new checksum and content. Only VERSION is affected:
newer versions stay applied, and the author is responsible for compatibility. It is
for fixing a migration on a staging database after merge, and allowed only when
`allow_rollback: true`.

A migration whose statements did not change — only comments, whitespace or the markers
([MODULE_FORMAT.md, "Versioned migrations"](MODULE_FORMAT.md#versioned-migrations)) —
is refused before any statement (exit 2): its Down would run for nothing.

---

## diff

Compare the schemas of two databases.

For example a staging database and production, or a database before and after a change.

```
modhouse diff --source DSN --target DSN [--format text|json]
```

- **Changes:** nothing.
- **Needs:** the DSNs of both databases.
- **Exit 2 on:** a difference.

```bash
modhouse diff --source "$STAND_DSN" --target "$PROD_DSN"
```

| Flag | What it does |
|---|---|
| `--source DSN` | the first database (required) |
| `--target DSN` | the second database (required) |

**Details**

It compares:

- the canonical DDL of the two databases ([TESTS_FORMAT.md](TESTS_FORMAT.md)), both
  formatted by the source server, the state tables and `.inner*` tables excluded: a
  line diff per object that differs;
- the tables each materialized view of both databases fires on
  (`system.tables.dependencies_table`): an edge the DDL does not show. A view dropped
  without `SYNC` and created again has been seen without it. Each such view is
  reported as `fires differently: …`.

Differences exit 2. `check consistency` and `modhouse check` compare the same.

The arguments of the calls of parameterised views are not compared, on any release:
from 26.11 the server shows them as `'[HIDDEN]'` (`pv(n = '[HIDDEN]')`), and canonical
DDL hides them on every release, so `pv(n = 10)` and `pv(n = 20)` are the same. A
password is compared alike: `'[HIDDEN]'` matches any value. An object that matches only
so, where one server shows a value the other hides (a URL password shown by 25.x, hidden
by 26.10), is listed as matching with that value not compared: `matching except values
one server hides (not compared): …`, JSON `unverified`. It is no difference. The query of
a URL is compared, and shown as a tag in a diff (`'https://h/x?[HIDDEN:1f2e3d4c]'`):
two different queries show different tags, no token reaches the output.

---

## version

Print the version of `modhouse`.

```
modhouse version
```

```bash
modhouse version
```

**Details**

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
