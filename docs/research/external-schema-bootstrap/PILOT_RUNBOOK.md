# Pilot: a project with an external migrator

Steps to try the bootstrap on a real project, and what to measure. Nothing here was run on
one: do not call a project compatible before its own results. Use disposable databases and
brokers only.

## 1. Find out first

| Question | How | A blocker when |
|---|---|---|
| The journal: engine, types, references | `SHOW CREATE TABLE <journal>`; `SELECT name, type, default_kind FROM system.columns …`; `dependencies_table` of `system.tables` | it is not [supported](../../spec/MODULE_FORMAT.md#initial-data) |
| How the tool decides what is applied | its documentation; a run on a restored journal | by more than the rows of that table (files, hashes of paths, another table) |
| Topology | `system.clusters`, engines of the tables | the journal does not replicate in a cluster, or there are several shards |
| Data the migrations insert | search them for `INSERT`, and compare `SELECT count()` of every table after a full run | tables of it are read by dictionaries or views: load them after the install |
| What starts on its own | Kafka tables, refreshable views, dictionaries | their addresses are not those of the test environment |
| Variants of the schema by environment or customer | conditions in the migrations | each needs a module of its own |

## 2. Make the module

```yaml
# modules/<m>/module.yaml
objects:
  <journal>: {initial_data: true}
```

```yaml
# modhouse.yaml
vars: {CH_DB: "${CLICKHOUSE_DB}"}
dump: {database_var: CH_DB}
install: {parallel: 4}
```

1. Create database A and run all migrations but the newest few with the tool itself.
2. `modhouse schema dump --module <m>` on A. Give the variables it lists in `vars`; look
   through `kept` and `check by hand`.
3. Dump again: `git diff` must be empty.

## 3. Compare the two ways

Each on a database made for it, with the same values, on an idle machine, three times.

| | Full run | Bootstrap |
|---|---|---|
| 1 | create C | create B |
| 2 | all migrations with the tool | `modhouse schema install --module <m>`, exit 0 and `installed` |
| 3 | | the tool again: the rest of the migrations, none of the old ones |
| 4 | | `modhouse diff --source C --target B`: exit 0 |
| 5 | the tests of the project | the tests of the project |

Independently of ModHouse compare `create_table_query` of `system.tables` and the version
columns of the journals; read every dictionary once; put a row into the source of every
materialized view.

Then break it once: change a value in `data/<journal>.jsonl` and install into D. It must be
refused, and the pipeline must not start the tool.

## 4. Write down

The versions of ClickHouse, ModHouse and the tool; the number of objects and migrations; the
time of each step apart (create, dump, install, the rest, the comparison, the tests), the median of
three; every variable added by hand; every difference and its reason. No speed is promised
before that.
