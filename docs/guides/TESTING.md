# Testing a project

What modhouse checks, how to write contracts and scenarios, and how to wire it all into
CI. The full format is in [spec/TESTS_FORMAT.md](../spec/TESTS_FORMAT.md).

---

## The checks

| Command | Needs | Checks |
|---|---|---|
| `modhouse lint [--base-ref REF]` | nothing | the module graph, `schema.lock` covering every schema file, file and object names, unique versions, linear migration order since REF, `ON CLUSTER` in schema files, idempotent DDL, defined variables, prefixes |
| `modhouse install` | ClickHouse | the schema installs; then `verify`: every object of `schema/` exists, on every replica (a refreshable MV on exactly one) |
| `modhouse test` | installed modules | smoke (objects exist), contracts, scenarios, layer dependencies |
| `modhouse check consistency --base-ref REF` | ClickHouse, git history, `test_environment: true` | `schema/` at REF + the migrations of HEAD gives the same DDL as `schema/` of HEAD; `schema.lock` matches `schema/` |
| `modhouse check --base-ref REF` | ClickHouse, git history, `test_environment: true` | all of the above in one run, on scratch databases: `lint`, `check consistency`, a fresh install, `test` |

The checks run in two places: on every pull request against a disposable ClickHouse
([CI pipeline](#ci-pipeline): `modhouse check`), and before a deploy against the target
environment, read-only ([Before a deploy](#before-a-deploy)).

`test` reads no modhouse state. It can also test a schema created by another tool, and
with `--no-scenarios` it is read-only and safe on any database, e.g. after a
production deploy.

## Contracts

A contract states what readers of an object rely on. One file per object in
`tests/contracts/`:

```yaml
# modules/shop/tests/contracts/v_orders_enriched.yaml
table: v_orders_enriched
checks: [compile, columns]
columns:
  - {name: id, type: UInt64}
  - {name: status, type: LowCardinality(String)}
  - {name: customer_name, type: String}
  - {name: country, type: String}
```

- `compile` runs `SELECT 1 FROM <table> LIMIT 0`, or `compile_query` when given. A
  parameterised view needs one, with parameter values:
  `compile_query: SELECT * FROM reports__v_revenue_by_period(from = '2026-01-01', to = '2026-01-31') LIMIT 0`.
- `columns` requires each listed column with exactly this type. Columns that are not
  listed may exist. A contract is the subset that readers rely on.

Write contracts for objects read outside the module, by other modules, BI tools or
services.

## Scenarios

A scenario loads fixtures into the module's tables and checks query results:

```yaml
# modules/shop/tests/scenarios/enrichment/scenario.yaml
name: enrichment
fixtures:
  - {name: customers, table: customers, file: fixtures/customers.jsonl}
  - {name: orders, table: orders, file: fixtures/orders.jsonl}
after_fixtures:
  - SYSTEM RELOAD DICTIONARY dict_customers
checks:
  - name: count
    query: SELECT count() FROM v_orders_enriched
    expected: "3"
  - name: enriched rows
    query: SELECT id, customer_name, country, status FROM v_orders_enriched ORDER BY id
    expected_rows_file: expected/enriched.json
```

Each scenario runs as follows: truncate the non-empty tables declared by the modules,
run `setup`, load the fixtures (JSONL), run `after_fixtures`, run the checks, run
`teardown`, truncate again. The cleanup runs also when a check fails. State tables and
tables no module declares are never truncated.

Three ways to compare:

| Field | Compares | Use for |
|---|---|---|
| `expected` | the first value of the first row, as text | counts, single values |
| `expected_rows` / `expected_rows_file` | all rows, every value as text (Go driver formatting) | small tables of strings and numbers |
| `expected_json_file` | rows as JSON from the HTTP interface; only the fields listed, with JSON types | decimals, dates, nullable values, wide rows; needs `connection.http_url` |

Tips:

- Always `ORDER BY`: rows are compared by position.
- Materialized views run on insert. Load what they look up (dictionary sources) in
  `setup`, before the fixtures that trigger them, and reload the dictionary there.
- Refreshable MVs run on a schedule. Trigger them in `after_fixtures`:
  `SYSTEM REFRESH VIEW <rmv>` and `SYSTEM WAIT VIEW <rmv>`.
- Dictionaries cache. `SYSTEM RELOAD DICTIONARY <dict>` after loading their source.
- Scenarios must not drop or create schema objects. A second `test` run, and `verify`,
  would find them missing.

Scenarios are destructive. `modhouse test` runs them only where `test_environment: true`
and refuses otherwise, before touching anything.

## Layer dependencies

For every object, `modhouse test` reads what it references from the DDL ClickHouse
stores for it: the tables and views it reads, the dictionaries and Join tables it
looks up, where an MV writes, what a dictionary loads from (the same object graph
`schema refresh` proves and records in `schema.lock`). An object declared by another
module must belong to one of its `depends_on`, and not to a `private` module. Objects
no module declares and objects in other databases are not checked. Parameterised views
and views that turn the analyzer off are checked like any other, on every version.
Tables computed at query time (`merge()`, `remote()`, a dictionary name built by an
expression) cannot be seen: `schema refresh` refuses them unless the object is declared
opaque (`graph.opaque`), and the layer case of such an object is reported as `SKIP`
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

GitHub Actions, with ClickHouse started from the project's compose file. The
`modhouse.yaml` of this project reads `test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"`
and its connection points at the compose ClickHouse (or set `MODHOUSE_DSN`):

```yaml
jobs:
  schema:
    runs-on: ubuntu-latest
    env:
      MODHOUSE_TEST_ENVIRONMENT: "true"
      BASE: ${{ github.event.pull_request.base.sha || 'HEAD~1' }}
    steps:
      - uses: actions/checkout@v4
        with: {fetch-depth: 0}
      - uses: actions/setup-go@v5
        with: {go-version: "1.26"}
      - run: go install github.com/gchernikov/modhouse/cmd/modhouse@latest
      - run: docker compose up -d --wait
      - run: modhouse check --base-ref "$BASE"
```

GitLab CI is the same command in one job with a Docker service, and
`BASE=$CI_MERGE_REQUEST_DIFF_BASE_SHA`.

## Before a deploy

Against the target environment, read-only (no `test_environment` needed):

```bash
modhouse plan                 # what install will do; plan --adopt for a database modhouse does not manage yet
modhouse install
modhouse verify               # every object of schema/ is there, on every replica
modhouse test --no-scenarios  # smoke, contracts, layer dependencies; no data touched
```

`--format json` gives one machine-readable document for every command and outcome
([CLI](../spec/CLI.md), "Output").

## Assertions beyond the formats

modhouse is a binary with no Go API yet: assertions go into scenarios
([TESTS_FORMAT](../spec/TESTS_FORMAT.md)), whose checks are SQL queries with expected
rows. A tool of your own can read the results with `--format json`.
