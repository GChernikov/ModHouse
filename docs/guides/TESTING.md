# Testing a project

What modhouse checks, how to write contracts and scenarios, and how to wire it all into
CI. The full format is in [spec/TESTS_FORMAT.md](../spec/TESTS_FORMAT.md).

---

## The checks

| Command | Needs | Checks |
|---|---|---|
| `modhouse lint [--base-ref REF]` | nothing | the module graph, `schema.lock` covering every schema file, file and object names, unique versions, linear migration order since REF, `ON CLUSTER` in schema files, idempotent DDL, defined variables, prefixes |
| `modhouse install` | ClickHouse | the schema installs; then `verify`: every object of `schema/` exists, on every replica (a refreshable MV on exactly one) |
| `modhouse test` | installed modules | smoke (objects exist), contracts, scenarios, module dependencies |
| `modhouse check consistency --base-ref REF` | ClickHouse, git history, `test_environment: true` | `schema/` at REF + the migrations of HEAD gives the same DDL as `schema/` of HEAD; `schema.lock` matches `schema/` |
| `modhouse check --base-ref REF` | ClickHouse, git history, `test_environment: true` | all of the above in one run, on scratch databases: `lint`, `check consistency`, a fresh install, `test` |

The checks run in two places: on every pull request against a disposable ClickHouse
([CI pipeline](#ci-pipeline): `modhouse check`), and before a deploy against the target
environment, read-only ([Before a deploy](#before-a-deploy)).

`test` reads no modhouse state. It can also test a schema created by another tool, and
with `--no-scenarios` it is read-only and safe on any database, e.g. after a
production deploy.

## Contracts

A contract states what readers of an object rely on: a CSV of the required columns, one
file per object in `tests/contracts/`, named after it:

```csv
name,type
id,UInt64
status,LowCardinality(String)
customer_name,String
country,String
```

`modhouse test` runs `DESCRIBE` of the object: it compiles, and each listed column
exists with exactly this type, as the server prints it (`Decimal(18, 2)` with the space;
the failure shows the server's type to copy). Columns that are not listed may exist. A
header alone only checks that the object compiles. A parameterised view needs a query
with parameter values next to it, `reports__v_revenue_by_period.sql`:

```sql
SELECT * FROM reports__v_revenue_by_period(from = '2026-01-01', to = '2026-01-31')
```

Write contracts for objects read outside the module, by other modules, BI tools or
services.

### Contracts of consumers

The strongest contract is the query a reader runs, written by the reader. An application
keeps its queries as files in its own repository, and your project brings that folder in
as `tests/contracts/<consumer>/`:

```text
modules/reports/tests/contracts/billing -> ../../../../consumers/billing/queries
consumers/billing/                      a git submodule: the repository of billing
  queries/revenue_by_country.sql        the query, as billing runs it
  queries/revenue_by_country.csv        optional: the columns billing reads (name,type)
```

`modhouse test` describes each query (`DESCRIBE (<query>)`): it compiles on your schema,
and with a `.csv` its columns have exactly those types. Parameters such as
`{from:Date}` get the default value of their type; a `<name>.params` file (`name,value`)
gives values where a value changes a type or names a table (`{t:Identifier}`). A pull
request of the schema that breaks a query of billing fails, before billing breaks in
production.

How the folder comes in is yours: a git submodule (`git submodule add <url>
consumers/billing`, CI checks out with submodules), a subtree, a copy by CI. modhouse
follows the symlink inside the repository only, and a symlink to nothing — a submodule
not checked out — fails `lint` and `test` with that reason instead of testing nothing:
every job that runs them, the one of a deploy with `test --no-scenarios` included,
checks out with submodules (`install` does not read tests and does not need them).
In `modhouse check` the server also tells what each query reads: a query that reads a
module its module does not depend on fails, and rule `public_tested` counts every public
object some query reads. See [examples/shop](https://github.com/gchernikov/modhouse/blob/main/examples/shop/README.md#an-application-that-reads-the-mart).

## Scenarios

A scenario is a folder of ordinary files: data to load, queries, and the results they
must give. There is no format to learn.

```text
modules/shop/tests/scenarios/enrichment/
  given/
    01_customers.jsonl          # rows of table customers
    02_raw_orders.sql           # INSERT of the messages from Kafka, good and broken
    03_reload_dictionary.sql    # SYSTEM RELOAD DICTIONARY dict_customers
  expect/
    enriched_rows.sql           # SELECT id, customer_name, country, state
                                #   FROM v_orders_enriched ORDER BY id
    enriched_rows.csv           # the result it must give
    nothing_lost.sql            # orders + rejected = every message of raw_orders
```

`given/` runs in the order of the numbers. A `.csv` (with a header) or `.jsonl` file is
inserted into the table named after the number, so materialized views fire as in
production. A `.sql` file is executed, statement by statement. A column the table does
not have fails the load: a typo never silently drops data.

Each query of `expect/` is a case. The server prints its result as CSV with a header,
and modhouse compares the text with the `.csv` next to it:

```csv
"id","customer_name","country","status"
10,"Ada","UK","new"
11,"Grace Hopper","US","paid"
12,"","","new"
```

You do not have to type the results. Write the query and run `modhouse test --update`:
it runs each query twice and writes its `.csv`. Read the file before committing it: it
is what the test will hold. If the two runs differ, it refuses and tells you: add an
`ORDER BY`, or remove `now()` or `rand()` from the query. A query that must fail gets an
`.error` file with the name of the error instead, e.g. `UNKNOWN_TABLE`. You write it by
hand, so a typo never becomes an expected error.

Each scenario runs as follows: truncate the non-empty tables declared by the modules,
run `given/`, run the queries of `expect/`, run `teardown.sql`, truncate again. The
cleanup runs also when a check fails. State tables and tables no module declares are
never truncated. Scenarios run over the HTTP interface, so they need
`connection.http_url`.

Tips:

- Always `ORDER BY`: rows are compared by position.
- The output is fixed by modhouse (TESTS_FORMAT.md, "Output"), so a result reads the
  same on every ClickHouse release. What still differs between releases you settle in
  the query: `-Merge` or `finalizeAggregation` for aggregate states, `round` for floats,
  `hex` for binary strings, `arraySort` for `groupArray`.
- Materialized views run on insert. Load what they look up (dictionary sources) first,
  then reload the dictionary, then load the rows that trigger them.
- Refreshable MVs run on a schedule. Trigger them in a `.sql` of `given/`:
  `SYSTEM REFRESH VIEW <rmv>; SYSTEM WAIT VIEW <rmv>;`.
- Dictionaries cache. `SYSTEM RELOAD DICTIONARY <dict>` after loading their source.
- `SET` does not carry to the next statement: put a setting into `SETTINGS` of the
  statement that needs it.
- Scenarios must not drop or create schema objects. A second `test` run, and `verify`,
  would find them missing.

Scenarios are destructive. `modhouse test` runs them only where `test_environment: true`
and refuses otherwise, before touching anything.

## Module dependencies

For every object, `modhouse test` reads what it references from the DDL ClickHouse
stores for it: the tables and views it reads, the dictionaries and Join tables it
looks up, where an MV writes, what a dictionary loads from (the same object graph
`schema refresh` proves and records in `schema.lock`). An object declared by another
module must belong to one of its `depends_on`, and be one that module exposes (`exposes`
in its `module.yaml`, when it lists them). Objects
no module declares and objects in other databases are not checked. Parameterised views
and views that turn the analyzer off are checked like any other, on every version.
Tables computed at query time (`merge()`, `remote()`, a dictionary name built by an
expression) cannot be seen: `schema refresh` refuses them unless the object is declared
opaque (`opaque: true` in `objects` of its module.yaml), and the case of such an object is reported as `SKIP`
with the reason. Turn the check off with `rules: {module_dependencies: disabled}`, or keep it as a warning (`WARN`, not a failure) with `warning`.

## Consistency and schema.lock

A fresh database gets `schema/`; an existing one gets the migrations. `check
consistency` installs both paths into scratch databases and compares every object,
and the tables each materialized view fires on (an edge the DDL does not show). A
forgotten `schema refresh` or a migration missing for a hand edit of `schema/` fails
here, and so does a view a migration re-created that no longer fires. It also fails when `schema.lock` does not match `schema/`. `adopt` relies on
that file.

It needs the git history of the base ref (`fetch-depth: 0` on GitHub) and permission
to create databases. When nothing under `modules_dir` changed since the base ref, it
succeeds without installing anything.

### Tests of a migration

A migration that changes data deserves a test of the data: a wrong backfill expression
or a cast that fails on real values passes every schema check. Put a scenario next to it
in `tests/migrations/<version>/`, with rows in the schema of before the migration:

```text
modules/shop/tests/migrations/20260115100000/
  given/01_orders.csv         # id,customer_id,amount,created_at: no status yet
  expect/statuses.sql         # SELECT id, status FROM orders ORDER BY id
  expect/statuses.csv         # every old order is "new"
```

`check consistency` loads `given/` before the migration on its upgrade path, runs the
migration, waits for the mutations it started, and compares `expect/`.
`check consistency --update` writes the results. The test runs while the migration is
new in the branch; after the merge it stays as documentation.

## CI pipeline

Run `modhouse check` on every pull request, against a disposable ClickHouse with the
production topology (a [cluster of one](CONFIGURATION.md#cluster-of-one) for a cluster
project) and the ClickHouse release of production:

```bash
modhouse check --base-ref "$BASE"      # --skip-tag external when no broker is available
```

It runs `lint --base-ref`, a fresh install into a scratch database, `test` there
and `check consistency`, in that order, stops at the first step that does not pass,
and names it (`== install: error`, `did not pass: test`). Exit 2 means the project has
problems (violations, failed cases, inconsistencies), exit 1 that a step could not run,
e.g. a migration the server refuses; an error of the server with a known code comes
with a `hint:` line. Before an upgrade of ClickHouse, run it on the target release too:
newer releases refuse some `CREATE`s older ones accepted. The steps are also commands of
their own, for a pipeline that wants them separately:

```bash
modhouse lint --base-ref "$BASE"
modhouse install
modhouse test
modhouse check consistency --base-ref "$BASE"
```

The CI of a pull request for GitHub
([`schema.yml`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/.github/workflows/schema.yml): ClickHouse from the
project's compose file) and GitLab
([`.gitlab-ci.yml`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/.gitlab-ci.yml): ClickHouse as a service) is in
[`examples/starter`](https://github.com/gchernikov/modhouse/tree/main/examples/starter), whose walkthrough the CI of modhouse runs.
Its `modhouse.yaml` takes everything that differs between environments from the
environment: `MODHOUSE_DSN`, `test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"`, the
HTTP endpoint of the scenarios.

### Findings in the merge request

modhouse writes text and its JSON document (CLI.md, "Output"); `--report json=PATH`
writes the document on a failure too. Its `messages` carry the level, code, file and
line of every finding, which `jq` turns into the formats a CI shows on the lines of a
change: [`ci/codequality.jq`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/ci/codequality.jq) (GitLab Code
Quality) and [`ci/annotations.jq`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/ci/annotations.jq) (GitHub
annotations), used by the CI files of the starter. Their `$dir` is `modules_dir` from the
root of the repository: the `file` of a message is relative to `modules_dir`.

- A finding without a file (a difference of `check consistency`, of `verify`, the final
  error) is no Code Quality entry and an annotation without a line; all of them stay
  in the log and the document.
- The fingerprint has the line: two equal findings in one file stay two, and a finding
  whose line moved counts as new.
- GitHub shows a limited number of annotations per step and job; the rest are in the
  log.
- Results of tests stay in the log and the document: there is no JUnit report.

## Before a deploy

Against the target environment, read-only (no `test_environment` needed):

```bash
modhouse plan                 # what install will do; plan --adopt for a database modhouse does not manage yet
modhouse install
modhouse verify               # every object of schema/ is there, on every replica
modhouse test --no-scenarios  # smoke, contracts, module dependencies; no data touched
```

`--format json` gives one machine-readable document for every command and outcome
([CLI](../spec/CLI.md), "Output").

## Assertions beyond the formats

modhouse is a binary with no Go API yet: assertions go into scenarios
([TESTS_FORMAT](../spec/TESTS_FORMAT.md)), whose checks are SQL queries with expected
rows. A tool of your own can read the results with `--format json`.
