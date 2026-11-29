# Testing a project

What ModHouse checks, how to write contracts and scenarios, and how to wire it all into
CI. The full format is in [spec/TESTS_FORMAT.md](../spec/TESTS_FORMAT.md).

---

## The checks

| Command | Needs | Checks |
|---|---|---|
| `modhouse lint [--base-ref REF]` | nothing | the module graph, `schema.lock` covering every schema file, file and object names, unique versions, linear migration order since REF, `ON CLUSTER` in schema files, idempotent DDL, defined variables, prefixes |
| `modhouse install` | ClickHouse | the schema installs; then `verify`: every object of `schema/` exists, on every replica (a refreshable MV on exactly one) |
| `modhouse test` | installed modules | smoke (objects exist), contracts, scenarios, module dependencies |
| `modhouse check consistency [--base-ref REF]` | ClickHouse, git history, `test_environment: true` | `schema/` at REF + the migrations of HEAD gives the same DDL as `schema/` of HEAD; `schema.lock` matches `schema/` |
| `modhouse check [--base-ref REF]` | ClickHouse, git history, `test_environment: true` | all of the above in one run, on scratch databases: `lint`, `check consistency`, a fresh install, `test` |

The checks run in two places: on every pull request against a disposable ClickHouse
([CI](CI.md): `modhouse check`), and before a deploy against the target environment,
read-only ([CI](CI.md#before-a-deploy)).

`test` reads no ModHouse state. It can also test a schema created by another tool, and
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

The strongest contract is the query a reader runs, written by the reader: an application
keeps its queries as files in its own repository, your project brings that folder in as
`tests/contracts/<consumer>/`, and `modhouse test` compiles each query on your schema
(with a `.csv`, the types of the columns it reads too). How to set it up and what to do
when a change breaks a reader: [Contracts](CONTRACTS.md).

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
and ModHouse compares the text with the `.csv` next to it:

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
- The output is fixed by ModHouse (TESTS_FORMAT.md, "Output"), so a result reads the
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

## In CI and before a deploy

`modhouse check` runs all of the above on every pull request; before a deploy the
read-only checks run against the target environment. Both, with the CI files to copy:
[CI](CI.md).

## Assertions beyond the formats

ModHouse is a binary with no Go API yet: assertions go into scenarios
([TESTS_FORMAT](../spec/TESTS_FORMAT.md)), whose checks are SQL queries with expected
rows. A tool of your own can read the results with `--format json`.
