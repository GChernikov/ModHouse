# Tests format and database checks

Status: specification for v0.1.

---

Release: v0.1 — smoke, contracts, scenarios, module dependencies, `verify` (missing,
replicas), consistency, `diff`.

## What `modhouse test` runs

For the selected modules, in install order, against a database where they are installed
(`modhouse install` runs first in CI, but any other way of creating the schema works:
`test` reads no ModHouse state tables). Scenarios are destructive and require
`test_environment: true` ([CONFIG.md](CONFIG.md)); `--no-scenarios` runs checks 1, 2, 4 only:

| # | Check | Source |
|---|---|---|
| 1 | smoke | `schema/` of the module |
| 2 | contracts | `tests/contracts/<object>.csv`, `tests/contracts/<consumer>/<name>.sql` |
| 3 | scenarios | `tests/scenarios/<name>/` |
| 4 | module dependencies | module graph + `system.tables` |

Objects skipped by `--skip-tag` (and what references them) are skipped consistently
(smoke does not expect them).

## Smoke

Every object declared in `schema/` of the module (not skipped by tag) exists in
`system.tables` of the current database. Object names are extracted with the same
`CREATE ...` recognition as in [MODULE_FORMAT.md](MODULE_FORMAT.md). Missing object → failure per object.

(`verify` performs the same check plus replica placement; see below.)

## Layout

Every file under `tests/` of a module has a place in the layout below; hidden files
(`.gitkeep`) are skipped. A file outside it is reported by rule `test_layout` (level
`error` by default: it fails `lint` and `check`, never a deployment): it would test
nothing, silently (a contract in the YAML of before, a typo in an extension).

```text
tests/
  contracts/
    <object>.csv     # name,type: the columns required
    <object>.sql     # optional: the query of a parameterised view
    <consumer>/      # a folder or a symlink to one: see Consumer contracts
      <name>.sql     # the query the consumer runs
      <name>.csv     # optional: name,type, the columns it reads
      <name>.params  # optional: name,value, values of its parameters
  migrations/
    <version>/       # see Tests of a migration: given/, expect/, teardown.sql
  scenarios/
    <name>/          # see Scenarios
      given/NN_<table>.csv, NN_<table>.jsonl, NN_<any>.sql
      expect/<query>.sql with <query>.csv or <query>.error
      teardown.sql
```

## Contracts

`tests/contracts/<object>.csv` (`CSVWithNames`): the header `name,type`, then one
required column per row. A missing directory means no contracts.

```csv
name,type
id,UInt64
status,LowCardinality(String)
amount,"Decimal(18, 2)"
```

- The case `contract/<object>` runs `DESCRIBE TABLE <object>` with
  `print_pretty_type_names = 0` (a nested type on one line): the object compiles and
  gives its types in one step. Every row must be a column of exactly that type string;
  columns not listed are allowed (a contract is the subset readers rely on). A failure
  names each missing column and the type the server gives.
- A header without rows only checks that the object compiles.
- A parameterised view needs `<object>.sql`, a query with parameter values
  (`SELECT * FROM v(from = 1)`): `DESCRIBE (<query>)` is run instead. Without it 25.5
  describes the view as no columns and 26.10 refuses; both fail the case. The query is
  one statement, as `expect/<query>.sql` is (see "Scenarios").
- A file without the header `name,type`, or a row of other than two fields, is an
  invalid test (exit 1, `project_invalid`); `<object>.sql` without `<object>.csv` is
  reported by `test_layout`.

<a id="contracts-of-consumers"></a>

## Consumer contracts

A contract is the part of the schema a reader relies on, so its strongest form comes
from the reader: the query an application runs. A folder `tests/contracts/<consumer>/`
holds the queries of one consumer, as files:

```text
tests/contracts/billing/          # often a symlink to the folder of queries of billing
  revenue_by_country.sql          # the query, as billing runs it
  revenue_by_country.csv          # optional: name,type, the columns billing reads
  top_customers.sql
  top_customers.params            # optional: name,value
```

- **The case `contract/<consumer>/<name>`** runs `DESCRIBE (<query>)` with
  `print_pretty_type_names = 0`: the query compiles, and with `<name>.csv` every listed
  column has exactly that type (as a contract by object). Without the `.csv` the query
  only has to compile. The query is one statement, as `expect/<query>.sql` is.
- **Parameters.** A `{name:Type}` of the query (found by the lexer, not in strings or
  comments) gets the default value of its type, as the server gives it
  (`defaultValueOfTypeName`); `<name>.params` (`name,value`) gives a value instead.

    A value matters where it changes a type (`toDecimal64(x, {s:UInt8})`, a tuple index); a
    name (`{t:Identifier}`) has no default and fails the case without a value. A value of
    `.params` the query does not use fails the case (a typo).

    The server decides the rest: with the analyzer off, a query parameter as an argument of
    a parameterised view (`v(from = {from:Date})`) is refused (code 38 on 25.5), and on 25.5
    the native protocol refuses a parameter named like a setting (`{limit:UInt32}`, code 26,
    also in `SELECT 1`); the contract fails there, as the application would.
- **The folder is brought in by the project**, by any means: a git submodule, a subtree,
  a copy by CI. ModHouse reads only the tree. A symlink is followed: the files of
  `modules_dir` are read inside the repository (the nearest folder above it with `.git`,
  `modules_dir` itself without one; through `os.Root`, so no symlink leads out of it),
  for example `tests/contracts/billing` → `../../../../consumers/billing/queries` with
  the submodule at `consumers/billing`. A symlink to nothing (a submodule not checked
  out) or out of the repository fails the case `contract/<consumer>` and is reported by
  `test_layout`; it is never skipped.
- **The folder holds only** `<name>.sql`, `<name>.csv` and `<name>.params`, one level; a
  `.csv` or `.params` without its `.sql`, or any other file, is reported by
  `test_layout`. A consumer keeps its queries as such files in its own repository: a
  query built in code moves to a file, so that the contract checks what the application
  runs.
- **What the query reads** is taken in `modhouse check` only (on its scratch database):
  each contract is described once more on one connection, with a `log_comment` and the
  analyzer pinned (the old one logs no table of a `DESCRIBE`; as the profile has it when
  the analyzer refuses the query), and the objects are read back from
  `system.query_log.tables` (the tables under a view included). The verdict of the
  contract is the `DESCRIBE` as the profile has it.

    A query that reads an object of a module that is neither its own module nor in its
    transitive `depends_on` fails its case, with the advice to add the dependency (`check`
    installs the selected modules with their dependencies, so the case never needs
    skipping); objects of other databases are the consumer's business. The same reads count
    for `public_tested` (below).
- `modhouse test` runs them on any database; `modhouse test --no-scenarios` before a
  deploy shows that the queries of the applications still compile on production.
- The base revision (`git archive`) holds neither symlinks nor the content of
  submodules: the consumer contracts run on the head.

### public_tested

Rule `public_tested` (model check, off by default; [CONFIG.md](CONFIG.md)) runs in the tests of
`modhouse check`: a case `public_tested/<object>` for every table, view and dictionary
of a public layer of the selected modules (not skipped by tag). It fails (warns at level
`warning`) when no contract names the object and no contract reads it, as the server
logs it. Every logged object counts, also one read through a view: the server does not
tell a direct read from one through a view (GUESSES). `lint` checks nothing for it and
notes that `check` does.

## Scenarios

A scenario is a folder `tests/scenarios/<name>/` (any name; folders run in the order of
their names) of ordinary files, run over the HTTP interface (`connection.http_url`; see
"Output"):

```text
tests/scenarios/enrichment/
  given/                       # run in the order of the names
    01_customers.csv           # data: the name after the number is the table
    02_reload_dictionary.sql   # statements
    03_raw_orders.jsonl        # data
  expect/
    enriched_rows.sql          # a query
    enriched_rows.csv          # its expected result
    no_negative.sql
    no_negative.csv            # only a header: no rows expected
    missing.sql
    missing.error              # the name of the expected error: UNKNOWN_TABLE
  teardown.sql                 # optional
```

- **`given/`**: `NN_<table>.csv` (`CSVWithNames`) and `NN_<table>.jsonl`
  (`JSONEachRow`) are the body of `INSERT INTO <table> FORMAT …`, into the real tables,
  so materialized views fire and nothing is mocked; `NN_<any>.sql` is executed. Data is
  read with `input_format_skip_unknown_fields = 0`: a column with a typo fails the load
  instead of being dropped silently (the server's default).
- **`.sql` files** (`given/`, `teardown.sql`) are split into statements as migrations
  are, one request each; a failure names the file, the statement and its line. `SET` is
  refused: over HTTP without a session it acts on its own request only (put the setting
  into `SETTINGS` of the statement).
- **`expect/<query>.sql`** is one statement, split as `given/` is: comments and a final
  `;` are allowed; a file of no statement or of more than one is an invalid test (exit 1,
  `project_invalid`). The server prints its result as `CSVWithNames` with the settings of
  "Output", and the text is compared **as is** with `<query>.csv`: row count and order
  count, so a query needs `ORDER BY`.

    A failure shows a line diff (`-` expected, `+` actual); when only CRLF line ends, a byte
    order mark or the line end after the last row differ, it says so (nothing is
    normalised).
- **`<query>.error`** holds the name of the error the query must fail with
  (`errorCodeToName` of the code in `X-ClickHouse-Exception-Code`); a trailing line end
  is ignored. A query that succeeds, or fails with another error, fails the case.
- A query with no `.csv` or `.error` fails its case (rule `test_layout` reports it in
  lint too), except under `--update`.

### Lifecycle (per scenario)

1. Truncate: `TRUNCATE TABLE IF EXISTS` every table **declared in `schema/` of a module
   of the project** with `total_rows > 0` and an engine matching `%MergeTree%`. Other
   tables (state tables, the table of a previous migration tool, anything undeclared)
   are never touched.
2. Run `given/` in order.
3. Run each query of `expect/`: the case `scenario/<name>/<query>`.
4. Run `teardown.sql`, then truncate again (step 1): always, also after a failure.

A failure outside `expect/` (truncation, `given/`, teardown) is the case
`scenario/<name>`; a failure in `given/` skips `expect/`. Every step goes to the address
of `http_url`, so a scenario reads from the node it wrote to.

### `modhouse test --update`

Runs each query of `expect/` that has no `.error` twice: a result that differs between
the two runs fails its case (a missing `ORDER BY`, `now()`, `rand()`); a stable result is
written into `<query>.csv` when it differs or is missing, and the written files are
listed (`updated` in the JSON result). An `.error` is written by hand, so a typo in a
query never becomes an expected error. `modhouse check` has no such flag: CI writes no
files.

### Output

A query over the HTTP interface is sent with `wait_end_of_query = 1`: without it a query
that fails in the middle of its result can answer status 200 with the error in the body
(25.5); with it the answer is 500, the code of the error in the header
`X-ClickHouse-Exception-Code`, and no partial rows. The text of a result is fixed by
these settings, which win over the profile of the user, and so is the loading of the data
files of `given/`:

| Setting | Value |
|---|---|
| `input_format_skip_unknown_fields` | `0`: a column the table does not have fails the load |
| `async_insert` | `0`: the rows are in the table when the INSERT answers |
| `distributed_foreground_insert` | `1`: an INSERT into a `Distributed` table answers when it is sent |
| `format_csv_delimiter` | `,` |
| `format_csv_null_representation` | `\N` (a string `\N` is printed in quotes) |
| `output_format_csv_crlf_end_of_line` | `0` |
| `output_format_csv_serialize_tuple_into_separate_columns` | `0`: a tuple is one column |
| `output_format_decimal_trailing_zeros` | `0` |
| `date_time_output_format` | `simple` |
| `bool_true_representation`, `bool_false_representation` | `true`, `false` |
| `output_format_json_quote_64bit_integers` | `0` |
| `output_format_json_escape_forward_slashes` | `0` |
| `print_pretty_type_names` | `0`: a type name on one line |
| `session_timezone` | `UTC` (a column with its own time zone prints in it) |

With them every type prints the same text on every release of the matrix, also under a
profile that sets other values (`internal/modtest/testdata/output`). What the server
prints differently on purpose is settled in the query: aggregate states through `-Merge`
or `finalizeAggregation`, `round` for floats, `hex` for binary strings, no raw `now()`
or `rand()`, `arraySort` for `groupArray`.

## Module dependencies

Rule `module_dependencies`, the boundaries of the modules (`depends_on`, `exposes`); not
the layers of `layer_order`. Inventory: object name → owning module, from `schema/` of all modules.

Real dependencies ("X reads or writes Y") are the references of the **object graph**
([DESIGN.md,
"Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)), read
from the installed database, not from the SQL files of the project: a lexical scan of the
DDL the server prints for every object (`system.tables.create_table_query`). The
references are:

- `FROM`, `JOIN`, `IN`, also of subqueries and CTEs (CTE names are not references);
- calls of parameterised views;
- the `TO` target and `DEPENDS ON` of (refreshable) materialized views;
- the first argument of `dictGet*`, `dictHas`, `dictIsIn`, `joinGet*` and `dictionary()`;
- the destination of `Buffer` / `Distributed`, the `Dictionary` engine;
- the `TABLE` / `QUERY` of a `CLICKHOUSE` dictionary source.

The scan needs neither `EXPLAIN` nor parameter values, so it works the same for
parameterised views and for queries that turn the analyzer off, on every version.
`schema refresh` proves the same graph against the server (`loading_dependencies_*`,
`dependencies_*`, `target_table`, `query_log` of a `DESCRIBE` probe, a data-flow probe;
[CLI.md](CLI.md)); the test reads it without probes.

- Dependencies in other databases and objects not in the inventory are ignored. Objects
  that refer to their own database through a variable (`${CH_DB}`) are resolved to the
  current database and checked.
- A table name computed at query time (`merge()`, `remote()`, `cluster()`, a
  dictionary name built by an expression) is refused by `schema refresh` unless the
  object is declared opaque (`objects` in module.yaml); the case of such an object is
  **skipped** with the reason, its other references still checked.
- Allowed modules for module M = M + transitive `depends_on`.
- A dependency on an object of a non-allowed module → failure:
  `object X of module A depends on Y of module B: B is not in depends_on of A`.
- A dependency on an object of another module that its `exposes` list (module.yaml) does
  not name → failure `object X of module A depends on Y of module B: B does not expose
  Y`. Without the list every object of B is exposed; `exposes: []` closes B (and the
  static `module_visibility` refuses a `depends_on` of it).
- One test case per object of the module that has dependencies: `dependencies/<object>`.

## verify

Runs on demand (`modhouse verify`) and automatically after `install` / `adopt`.

| Part | Semantics |
|---|---|
| missing | every object from `schema/` of the selected modules (not skipped by tags) exists on at least one replica |
| misplaced | in cluster topology (`clusterAllReplicas(<cluster>, system.tables)`) an object exists on every replica, except RMVs and objects with `replicas: one` (`objects` in module.yaml), which must exist on **exactly one** replica of the cluster, and with `replicas: one_per_shard`, on exactly one replica of every shard (the shard of a replica: the row of `system.clusters` it marks `is_local`); in replicated topology every object on every reachable replica |

Result: lists of present, missing and misplaced objects; exit code 2 if anything
is missing or misplaced.

## Canonical DDL (consistency, diff, schema.lock)

DDL is compared as **canonical DDL**: `SHOW CREATE TABLE` output, a URL redacted (below),
formatted by the server on one line (`formatQuerySingleLine`, the only form whose format → parse → format the
server asserts; with `print_pretty_type_names = 0`; the formatter of one server gives
the same text whatever version printed the input), then normalised on its tokens:

1. `db.name` → `name`, only where `name` is an object of the database: a column
   `db.name` of a Nested `db` stays when name is not an object; ambiguous expression
   qualifiers shadowed by an alias (with `AS`, or without it after a table or subquery of
   `FROM` / `JOIN`) or a CTE are also kept, but not where a name can only be a table: after
   `FROM`, `JOIN`, a further table of `FROM`, the first argument of `dictGet`, `joinGet`, ….
   After `IN` (`IN (db.t)`) only the server knows whether an alias of an expression has such
   a column: it is kept, and a comparison takes it for the table. Also inside the string literal that names a dictionary, a Join table or the
   table of `cluster()` (`dictGet('db.dict', …)`, `joinGet`, `cluster('c', 'db.t')`,
   `clusterAllReplicas`; another literal `'db.name'` is data) and in a parameterised-view call printed as one quoted name (`` `db.pv`(…) ``,
   25.8+), written in backquotes and formatted again (which names the server quotes is a
   keyword list of each release). Other databases, `default` included, stay.
2. The SQL of a dictionary `QUERY '…'` / `INVALIDATE_QUERY '…'`: qualifications as in 1
   and `database = 'db'` → `database = '<db>'` for a `CLICKHOUSE` source without `HOST`
   or a named collection, in a query that reads only `system.parts` (no projection
   mentioning `database`, shadowing alias, join, `WITH`, `UNION`, subquery or second
   table, the column unqualified): elsewhere
   the column may be data, and two values of it stay different. Comments are dropped,
   whitespace between tokens collapsed to one space.
3. Dictionary `DB 'db'` of such a source → `DB '<db>'`; the database argument `'db'` of
   the `Distributed`, `Buffer` and `Merge` engines and of the table functions `merge`,
   `cluster`, `clusterAllReplicas` (the server stores `currentDatabase()` there as the
   name) → `'<db>'`. The names of another source or host (including a named collection) and the
   arguments of `remote` and `remoteSecure` (another server) stay as written,
   including remote calls inside dictionary query strings. Such names are compared so:
    - In a scratch database, whose name is random, every name equal to it is the
      database, a string literal of a dictionary query too: `schema refresh` writes
      `'<db>'` into the lock and the database variable into a file, and `check
      consistency` compares scratch databases alike.
    - `schema.lock` with a database: `'<db>'` of the lock is the name of that database.
      A dictionary of another database is a difference.
    - Two live databases (`diff`): a name is the database of its side only by its place
      (the `DB` of a source with a `HOST`, the database or `'db.t'` of `remote()`, a qualifier of an
      object, the cases of 1 and 2). Two objects that are equal only so match as
      unverified (`unverified_databases`): the DDL does not tell whether the other server
      is the one of each database. Any other literal of a query is data, also one equal to
      the name of the database or to `db.object`: two different values are a difference.
4. Replicated engines: the Keeper path and replica name (the two leading string
   arguments) → `'<path>', '<replica>'`; other arguments (the version column of
   `ReplicatedReplacingMergeTree`, …) are compared.
5. `PASSWORD '…'` → `PASSWORD '[HIDDEN]'`, as the server shows it.
6. `DEFINER = <user> SQL SECURITY DEFINER` removed: ClickHouse adds it (to materialized
   views, 25.3+) with the creating user, which differs between environments.
7. The value of every argument of a call of a parameterised view of the database
   (`system.tables.parameterized_view_parameters`) → `'[HIDDEN]'`, on every release:
   26.11+ shows no other text (`pv(n = '[HIDDEN]')`), so no comparison sees the value.

**No URL reaches the formatter** (nor `EXPLAIN AST`): the URL argument of `URL`, `S3`,
`S3Queue`, `HDFS` and the `URL` of a dictionary `SOURCE` is sent as a marker literal
derived from its value, and the literal comes back after the server answers, quoted as
the server quotes a literal. Releases before 26.10 show the password of a URL in `SHOW
CREATE`, no release hides a token in its query, and the server logs what it formats. The
password of the userinfo becomes `[HIDDEN]` (`'https://u:[HIDDEN]@h/x?dataset=orders'`),
as 26.10 shows it; the scheme, user, host, path and query stay and are compared: two URLs
that differ in the query read different data. URLs elsewhere (a table function in the
query of a view) are not hidden.

The result is valid SQL and the normalisation is idempotent, also after another
`formatQuery`. `diff` formats both databases with the source server. Two canonical
texts are equal when they are equal, or when they differ only in parentheses and
`EXPLAIN AST` of both on the comparing server is equal. A difference is shown as a line
diff of the two canonical texts formatted for a person (`formatQuery`, multi-line).
`schema.lock` entries written before 0.1 are multi-line; comparing formats them again.

A string literal with `[HIDDEN]` matches a literal equal to it with each `[HIDDEN]` as
any text: a secret one release shows and another hides.

## check consistency

The command, its flags and what it needs: [`check consistency`](CLI.md#check-consistency).
This section is how it compares.

For the selected modules and their dependencies, database A gets `schema/` from the base
ref, then the migrations from HEAD; database B gets a fresh install from HEAD.

- All objects except the state tables and `.inner*` tables are compared as canonical DDL
  (the `.inner*` names depend on UUIDs; the MV DDL itself is compared). An object present
  on only one side, or with different DDL, is a failure.
- When the schema file of such an object changed since the base ref, the failure also says
  that the file was edited without a migration (`schema/` is written by `schema refresh`).
- Objects tagged `external` are included by default; `--skip-tag` can exclude them.
- No data is inserted, but external-engine tables with their MVs **do connect to brokers**
  when those are reachable (Kafka consumers start on creation), so scratch databases are
  allowed only with `test_environment: true`.
- Scratch databases are named `modhouse_scratch_<UTC time>_<random>`. A run drops only the
  databases it created, also after a failure or a signal, and warns of those older than an
  hour (left over by a killed run).
- `check consistency` reads no ModHouse state of the connected database.
- It is skipped (success) when the files under `modules_dir` at the base ref and in the
  working tree are identical.

Details:

- By default database A and database B each hold all selected modules with their
  dependencies (one install per path, the two paths at the same time); every
  difference is reported for the module of the object: the module whose `schema/`
  declares it, otherwise the module whose part of the install created it.
- `--isolated`: every selected module is checked in a
  pair of its own with only its dependencies, so a module that relies on objects of a
  module outside its `depends_on` fails; a difference in a dependency is reported for
  each module that installs it. Up to 4 modules run at the same time.
- Both databases are installed as by `schema refresh`: `dump.database_var` is set to the
  scratch database.
- `schema.lock`: every object of `schema/` of the module (not skipped by tag) in
  database B is compared with `schema.lock` exactly as `adopt` does; a module with
  `schema/` but without `schema.lock` is a failure ("run `modhouse schema refresh`").
  Migration-only modules need no `schema.lock`. So is a migration after the `migration`
  of `schema.lock`: database B runs it after the bootstrap
  ([CLI.md, "install"](CLI.md#install)). Even if A and B agree, no schema file has its
  change; the stale migration is reported independently.
- **Down roundtrip** (rule `down_roundtrip`, default level warning): for a module of
  the base whose migrations added since the base ref **all** have a Down section, their
  Down sections run in database A, the oldest of them included (newest first, modules in
  reverse install order; the module alone, not the modules that depend on it). The objects of such modules must then equal
  `schema/` of the base ref installed into a third database; then the migrations run
  again and must equal database B. A difference, or a Down or Up that fails, is a
  finding: a warning (`warning: down roundtrip: …`, JSON `roundtrip_warnings`), or with
  level `error` a failure (`roundtrip`). Down is not required: a module with a new
  migration without Down, or new at HEAD, is not checked. The schema only, no data.
- **Tests of a migration** run on the upgrade path (below).

## Tests of a migration

`tests/migrations/<version>/` of a module is a scenario around the migration `<version>`
of the module: the same `given/`, `expect/` and `teardown.sql` as a scenario, with the
migration between `given/` and `expect/`. It catches a wrong backfill, lost rows, a
cast that fails on real values, for the data its author put into `given/`.

```text
tests/migrations/20260201000000/
  given/01_orders.csv        # rows in the schema before the migration
  expect/backfilled.sql
  expect/backfilled.csv
```

- `check consistency` runs it on its upgrade path, in one pass over the new migrations in
  order. For a migration with a test:
    1. the declared tables are truncated, as before a scenario, and `given/` runs;
    2. the migration runs;
    3. `modhouse` waits until the database has applied it: no unfinished mutation of the
       database (`alter_sync = 2` does not wait for the mutations a migration starts), and
       `SYSTEM SYNC REPLICA` of each Replicated table;
    4. `expect/`, `teardown.sql` and the truncation.

    Its cases are `migration/<version>/<query>`, in the `tests` of the module.
- A test runs while its migration is new relative to the base ref and executed on the
  upgrade path (a module new at HEAD is bootstrapped from `schema/`: its migrations are
  recorded, not executed, and their tests do not run). After the merge the folder stays
  as documentation: `given/` fits the schema of its time.
- A folder whose version is not a migration of the module fails rule `test_layout`: a
  migration renamed by hand must not silently lose its test.
- A failed case is a finding of `check consistency` (`tests_failed` when the schema is
  consistent); a migration that fails stops the check as on any upgrade path.
- `check consistency --update` writes their results as `test --update` does.
