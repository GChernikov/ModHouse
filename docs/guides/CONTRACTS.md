# Contracts of consumers

How to let the applications that read your ClickHouse state what they need, so that a
change of the schema that breaks one of them fails its own pull request instead of a
production release. The format is in
[TESTS_FORMAT.md](../spec/TESTS_FORMAT.md#contracts-of-consumers).

## What it is

A contract of a consumer is the set of queries an application runs against your schema,
as files, kept by the application. Your project brings them in, and `modhouse check`
compiles every query against the new schema on each pull request. With an optional
`.csv` next to a query, the columns it reads must also keep their exact types.

## Why

Without it, the owner of the schema learns that a column was used from the incident:
the schema is deployed, the application fails. A contract by object
(`tests/contracts/<object>.csv`) helps, but it is written by the owner of the schema,
who guesses what readers use. The query of a reader is not a guess: it is the text the
reader runs. The dependency is inverted: the schema depends on what its readers declare,
and the owner sees it in review.

## How to bring it in

### 1. The application keeps its queries as files

In the repository of the application, one statement per file, run as it is (the
application reads the file and passes the parameters):

```text
billing/queries/
  revenue_by_country.sql      the query
  revenue_by_country.csv      optional: name,type of the columns billing reads
  top_customers.sql
  top_customers.params        optional: name,value where a value changes a type
```

From [`examples/shop`](https://github.com/gchernikov/modhouse/tree/main/examples/shop/consumers/billing),
`revenue_by_country.sql`:

```sql
--8<-- "examples/shop/consumers/billing/queries/revenue_by_country.sql"
```

and `revenue_by_country.csv`:

```csv
--8<-- "examples/shop/consumers/billing/queries/revenue_by_country.csv"
```

A parameter such as `{from:Date}` gets the default value of its type; a `.params` file
gives a value where it matters (a name of a table as `{t:Identifier}`, a value that
changes a type).

### 2. The project of the schema brings the folder in

Any way works; ModHouse only reads the tree:

```bash
git submodule add <url of billing> consumers/billing
ln -s ../../../../consumers/billing/queries modules/reports/tests/contracts/billing
```

The folder goes into the module whose objects the application reads, as
`tests/contracts/<consumer>/`. A symlink is followed inside the repository only.

### 3. CI checks out with submodules

Every job that runs `lint`, `test` or `check` checks out the submodules: a symlink to
nothing (a submodule not checked out) fails with that reason instead of testing nothing.
`install` does not read tests and does not need them.

### 4. What a pull request of the schema now runs

`modhouse check` describes each query on the fresh install of the branch (`DESCRIBE
(<query>)`): it must compile, and with a `.csv` every listed column must have exactly
that type. It also learns from `system.query_log` what each query read (this needs
query logging on the server, on by default, and the grant of `SYSTEM FLUSH LOGS`):

- a query that reads a module its module does not depend on fails;
- rule `public_tested` counts every public object some query reads as tested.

### What it does not check

A contract checks that the queries compile and keep the declared types, with the
parameter values of the `.params` file or the defaults of their types. It does not run
them for their results, try other values of the parameters, measure their speed, or
check the grants of the application's user. Scenarios test results
([Testing](TESTING.md#scenarios)).

## When a change breaks a reader

The pull request of the schema fails with the query and the reason. Then:

- **The reader can adapt first.** The application changes its query to work with both the
  old and the new schema, ships, and the project of the schema moves the submodule to
  that commit; the change of the schema passes.
- **The change is deliberate.** A migration that drops or retypes a column of a public
  object marks it with `-- +modhouse breaking <object>: <reason>` (rule
  `public_contract`), and the readers agree on the timing; the query is updated in the
  same round. The marker satisfies `public_contract`, not the contract: a query that no
  longer compiles keeps failing until the reader's folder holds the new query.

Moving the submodule is a normal commit of the project of the schema: who does it, and
when, is the arrangement between the two teams. ModHouse only makes the dependency
visible and checked.
