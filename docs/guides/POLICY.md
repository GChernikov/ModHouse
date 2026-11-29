# Schema and migration policy

Rules for changing a ClickHouse schema managed by ModHouse. They are what the checks of
ModHouse assume; a project may add its own (naming, review) on top. Not every rule here
is enforced: some are project errors that stop every command, some are checks of
`lint` and `check` at a level you configure ([Rules](../spec/RULES.md)), and the rest
are practices of the team and the people who run the environments. None of them stops
`install` except the project errors and its preflight. The repository is the source of
truth for the schema, not for the data.

Reference: [module format](../spec/MODULE_FORMAT.md), [CLI](../spec/CLI.md).
Templates for hard changes: [MIGRATION_PLAYBOOK.md](MIGRATION_PLAYBOOK.md).

---

## Principles

1. **The repository is the source of truth.** Every environment can be rebuilt from
   `schema/` and reaches an equivalent schema by applying the migrations. Nobody
   changes a managed database by hand.
2. **People write migrations.** ModHouse never generates them; it checks that they lead
   to `schema/` (`check consistency`).
3. **Applied migrations do not change.** A fix is a new migration.
4. **A module owns its objects.** It changes only its own objects and reads only from
   itself and its declared dependencies.
5. **The SQL is written for production's topology.** On a cluster, every
   environment, including a laptop, runs a cluster (a "cluster of one",
   [CONFIGURATION.md](CONFIGURATION.md#cluster-of-one)). ModHouse never rewrites SQL.

## What goes where

| Place | Contains | Changed by |
|---|---|---|
| `schema/**/<object>.sql`, `schema.lock` | the desired state, one object per file (any folders); the lock with the order | `modhouse schema refresh` once the module is installed somewhere; written by hand only for a module that is not installed anywhere yet |
| `schema.lock` | canonical DDL of the objects of `schema/` | `schema refresh` / `schema dump`, never by hand |
| `migrations/<version>_<name>.sql` | a change of an installed module, executed once | a new file per change, named by the current UTC time |
| `tests/` | contracts and scenarios ([TESTING.md](TESTING.md)) | by hand |

A fresh database gets `schema/` and records the migrations as applied without running
them. A database where the module is already installed gets only the migrations it has
not applied yet. Both paths must end in equivalent schemas (the same objects, canonical
DDL and tables views fire on; not the same data). `check consistency` proves that in CI, and the [workflow below](#changing-an-installed-module) keeps it true.

## Versioned migrations

- Name: `<version>_<description>.sql`, the version by convention the current UTC time
  (ported migrations may keep a shorter number;
  [Module format](../spec/MODULE_FORMAT.md#versioned-migrations)). Versions are unique
  in the whole project. Create the file yourself:
  `$(date -u +%Y%m%d%H%M%S)_<description>.sql` in `migrations/` of the module.
- **Immutable once applied.** `install` refuses to run when the file of an applied
  migration changed. On an environment with `allow_rollback: true`, `reapply VERSION`
  runs the Down of the applied version and then the edited file. Everywhere else, write
  a new migration.
- **Linear per module.** A migration must be newer than every migration of its module
  on the target branch. `lint --base-ref` enforces this in CI. When the target
  branch has moved on, rename your files to versions above its latest (the error names
  the version).
- **Every statement can run twice.** ClickHouse DDL is not transactional. After a
  failure, `install` runs the migration again from its first statement. Rule
  `idempotent_ddl` requires `IF [NOT] EXISTS` (or `CREATE OR REPLACE`) for `CREATE` /
  `DROP` of tables, views, materialized views and dictionaries, and for
  `ALTER … ADD / DROP COLUMN | INDEX | PROJECTION`; write views as
  `CREATE OR REPLACE VIEW`. `RENAME`, `EXCHANGE` and `INSERT` have no idempotent form:
  rule `non_idempotent_statement` warns of them, and backfills and other statements
  must be written to be repeatable ([playbook](MIGRATION_PLAYBOOK.md#backfills)).
  Repeatable is not the same as checked: `ADD COLUMN IF NOT EXISTS status String` skips
  a `status` that already exists with another type, and `CREATE TABLE IF NOT EXISTS`
  keeps a table that differs from the statement. Such drift is not caught by the
  re-run; `verify` sees only missing objects, `diff` compares two databases when you
  run it. After a failure whose outcome is unknown (a timeout, a lost connection), first
  find out what ran ([If a deployment fails](MIGRATION_PLAYBOOK.md#if-a-deployment-fails)),
  then run `install` again.
- **One concern per migration.** Smaller migrations fail and recover more clearly.
  Put a non-repeatable step, such as `EXCHANGE TABLES`, in a migration of its own.
- **Down is optional.** A `-- +modhouse down` section lets environments with
  `allow_rollback: true` run `rollback` / `reapply`. Without it the migration cannot
  be rolled back. Write a Down when the change is reversible without data loss.
- **Cluster:** write `ON CLUSTER '{cluster}'` in every DDL statement, except for objects
  that live on one replica (refreshable MVs, built in). Rule `on_cluster` checks
  schema files and migrations. `SYSTEM REFRESH | WAIT | STOP | START | CANCEL VIEW` has
  no `ON CLUSTER`: the server refuses it.

## Views, dictionaries and reference data

- A view or dictionary is its file in `schema/`; a change is a migration with
  `CREATE OR REPLACE`, and `schema refresh` rewrites the file.
- Small reference data (statuses, codes) is a view over `VALUES` in `schema/`: it is in
  a fresh install and cannot duplicate rows (`examples/shop`, `v_order_statuses`). A row
  inserted by a migration is not in a fresh install, which runs no migration.

## Changes by risk

| Change | How |
|---|---|
| New table, view, dictionary, MV | a migration with `CREATE … IF NOT EXISTS` (or `CREATE OR REPLACE` for views) |
| Add a column | `ADD COLUMN IF NOT EXISTS`; safe |
| Change a view or dictionary | a migration with `CREATE OR REPLACE` |
| Change the query of an MV | `ALTER TABLE … MODIFY QUERY` ([playbook](MIGRATION_PLAYBOOK.md#change-the-query-of-a-materialized-view)) |
| Drop or rename a column | a migration of its own, after every reader has been changed; dependants are not updated by ClickHouse |
| Change `ORDER BY`, `PARTITION BY`, the engine | recreate the table ([playbook](MIGRATION_PLAYBOOK.md#recreate-a-table)) |
| Change a Kafka (or another external-engine) table | drop and recreate the table and its MV ([playbook](MIGRATION_PLAYBOOK.md#change-a-kafka-table)) |
| Drop an object | `DROP … IF EXISTS` after its readers are gone; `schema refresh` removes the file |

## Backfills

- Done by migrations, so that every environment gets them and they are reviewed.
- Repeatable: a re-run after a failure must not duplicate rows.
- Prefer `INSERT … SELECT` and mutations that converge (`MATERIALIZE COLUMN`,
  `UPDATE … WHERE` the value is still wrong) to rewriting large tables.
- Stop the stream that writes into the table when the backfill and the stream could
  overlap ([playbook](MIGRATION_PLAYBOOK.md#pause-a-stream)).

## Naming

Without phase folders the path no longer shows what an object is, so let the name
show it. Recommended (ModHouse works without it):

| Kind | Name | Example |
|---|---|---|
| table | the entity | `customers`, `reports__daily_revenue` |
| streaming table | the engine in lower case + `_` + topic or entity | `kafka_orders`, `nats_events`, `rabbitmq_payments` |
| raw table: what a view over a stream writes into | `raw_` | `raw_orders` |
| view, parameterised view | `v_` | `v_orders_enriched` |
| materialized view | `mv_` | `mv_raw_orders` |
| refreshable materialized view | `rmv_` | `reports__rmv_customer_snapshots` |
| dictionary | `dict_` | `dict_customers` |

The module prefix comes first and ends with two underscores, so that it never reads
as part of the name: `reports__` + `mv_daily_revenue`; set it as `prefix: reports__` in
`module.yaml` and the rule `module_prefix` keeps every object of the module in line. Folders (`kafka/`,
`billing/`) are free and change nothing; the file name is the object name.

To enforce it, name the standard in `modhouse.yaml` (the shop example does); rule
`naming` checks each object, after the module prefix:

```yaml
naming:
  standard: recommended  # v_, mv_, rmv_, dict_; raw_ for raw tables; {engine}_ for streams
```

Built-in standard: `recommended` (this table). Write your own, or change
the standard, by three keys (an empty pattern drops one of the standard):

```yaml
naming:
  standard: recommended
  kinds:   {view: "vw_*", dict: ""}     # table, view, mv, rmv, dict, other
  roles:                                # stream: a table of any streaming engine; raw: its target
    stream: "{engine}_*"                # {engine}: the engine in lower case (roles.stream only)
  engines:                              # engine name patterns, any engine of ClickHouse
    RabbitMQ: "rmq_*"                   # a prefix of its own instead of rabbitmq_
    Distributed: "dist_*"
    "*Log": "log_*"
```

The pattern of an object is the most specific that applies: of its engine, else of its
role, else of its kind; without one the name is free. Roles come from the graph, not
the name: a **stream** is a table of a streaming engine (Kafka, RabbitMQ, NATS, FileLog,
S3Queue, AzureQueue and `graph.streaming_engines`), so `{engine}_*` covers every broker,
also one added to the graph; a **raw** table is the target (`TO`) of a materialized view
that fires on a stream (`schema.lock`). A name with the pattern of something the object
is not is refused as well: a table `v_snapshot`, a MergeTree table `kafka_archive`, a
`raw_manual` that no view over a stream writes into. The rule
is not applied to the base revision of `check consistency`: a project turns it on
without renaming its history.

Whatever the convention, `lint` refuses names that would break on some machine or
collide: two objects whose names differ only in case (`Orders`, `orders`: one file on a
case-insensitive file system), a name a file cannot have (a space, `/`, `:`, a leading
dot, …), the same name in two folders, and the name of a ModHouse state table.

## Layers and model checks

A DWH stays readable when data flows one way: sources, raw landing tables, cleaned
core entities, marts that others read. Name the layer and let CI check that nothing
reads a later one:

```yaml
layers:
  standard: recommended   # source → raw → staging → core → mart; raw_, stg_, fct_ / dim_, mart_
```

The layer prefix follows the kind prefix: `v_stg_orders` (a staging view),
`fct_orders` (tables have no kind prefix), `mv_fct_orders` (the view into it),
`dict_dim_customers`, `raw_orders` and `mv_raw_orders`. A name without a layer prefix
takes the layer of its folder: a file in `schema/core/` (or below it) is of layer core.
A project whose modules are each one layer needs no prefixes at all, only the folder of
the layer in every module. A prefix and a folder that say different layers, a view
whose name or folder is not the layer of the table it writes into, and a layer folder
inside another are violations: a name and a place promise a layer. Sources
need neither: a Kafka table, a MySQL table or a dictionary over HTTP is a source by its
engine, and a Kafka table a view writes into is a sink of the layer of its writer.

Rule `layer_order` compares the layer a name declares with what the object does by the
**references the server confirmed** when `schema refresh` wrote `schema.lock` — never by
reading SQL (a CTE named like a table, a `GROUP BY` in a subquery are why). A reference
the server records nowhere (`dictGet` in a view, `DEPENDS ON`, the destination of a
Buffer) is skipped and named in a note: an unchecked edge, never a false violation.
Restrict a layer further with `reads` (`mart: [core, mart]`: marts do not read raw).

The **model checks** are disabled until turned on ([RULES.md](../spec/RULES.md#the-data-model)). Choose by what hurts:

| If you have | Turn on |
|---|---|
| streams (Kafka, NATS, …) | `stream_consumed`, `stream_errors`, `single_writer` with `scope: raw` |
| aggregating MVs | `aggregate_target` |
| tables several views write into | `single_writer` (allow a deliberate union in `objects` of the module) |
| hand-made leftovers | `naming` (its `forbidden` patterns work without others), `unread_objects` (allow what the application reads in `objects` of its module) |
| objects other teams read (`public` layers) | `public_contract` and `public_tested` (in `modhouse check`), `public_documented` |

`public_contract` refuses a change that breaks readers of a public object — a column
dropped or renamed, a type narrowed — unless the migration says so on purpose:

```sql
-- +modhouse breaking v_orders: the status moves to v_order_statuses (agreed with BI, 2026-11)
ALTER TABLE …
```

## Module boundaries

Three boundaries, each with words of its own:

| Boundary | Says | Words |
|---|---|---|
| Modules | who owns an object and which modules may depend on it | `depends_on`, `exposes`; rules `module_dependencies` (cases `dependencies/<object>`), `module_visibility`, `no_foreign_writes` |
| Layers | the direction of the data: raw → core → mart | `layers`, layer prefixes, layer folders; rule `layer_order` |
| Public layers | what applications read: documented, tested, kept compatible | `layers.public`; rules `public_documented`, `public_tested`, `public_contract` |

A module of reports may depend on `orders_v` of module `shop` (modules) only if `shop`
exposes it, and only reads the core layer (layers); whether `orders_v` needs a contract
depends on its layer, not on `exposes`.

- A module declares what it reads: `depends_on` in `module.yaml`. `modhouse test`
  checks every view, MV, refreshable MV and dictionary of a module against it, using
  the dependencies ClickHouse reports (check `module_dependencies`).
- An object name belongs to exactly one module and one file (`unique_object_names`). A module with a
  `prefix` names all its objects with it (`module_prefix`).
- A module does not alter, drop, truncate or insert into the objects of another module.
  Ask the owner for a change, or move the object (rule `no_foreign_writes`: a statement
  of a module, a migration or the `TO` of a materialized view, changes only its own
  objects).
- A module may list what other modules depend on: `exposes: [orders_v]` in its
  module.yaml (`modhouse test` fails a reference to another of its objects, rule
  `module_dependencies`). `exposes: []` closes it: it may use others, nobody may depend
  on it (rule `module_visibility`). Without the key every object is exposed.
- A new migration that destroys data — `DROP TABLE`, `DROP COLUMN`, `TRUNCATE`, a table
  created again — says so: `-- +modhouse allow destructive_change: <reason>` on the line
  before it (rule `destructive_change`, `lint --base-ref` and `modhouse check`). `plan`
  lists such statements of the migrations it would execute.

## Operations

- No manual DDL on managed databases. If an emergency needed one, write the matching
  migration right away. `verify` reports objects that are missing or misplaced.
- `rollback` / `reapply` only where `allow_rollback: true`. A project usually turns
  this on per environment, through an env variable.
- A failed deploy goes forward, not back: read what ran by the `run_id` of the error,
  fix the migration if needed, run `install` again and check the result
  ([playbook](MIGRATION_PLAYBOOK.md#if-a-deployment-fails)).
- Scenarios truncate tables and load data. `test_environment: true` belongs only to
  disposable databases (CI, local). Use `modhouse test --no-scenarios` on shared
  environments.
- `install` verifies the result. On a cluster, keep the lock on (the default) when
  several processes may run `install` at once, e.g. one per starting container.

## Changing an installed module

1. Create `migrations/$(date -u +%Y%m%d%H%M%S)_<description>.sql` in the module and write the SQL (idempotent,
   `ON CLUSTER` on a cluster, Down where it makes sense).
2. `modhouse install` on your local database; `modhouse test`.
3. `modhouse schema refresh --module M` (against `base_ref`, the target branch) rewrites `schema/` and
   `schema.lock`. Commit them with the migration.

`schema/` of an installed module is what `schema refresh` writes, not a source: every
change is a migration. A schema file edited by hand fails `schema refresh` and the
`consistency` step of CI, which name the file; an edit of an object that a migration
changes too is overwritten by the refresh (the file comes from the migrations), a
comment included. A module installed nowhere yet may have its schema files written by
hand.
4. Open the pull request. CI runs `modhouse check` ([CI](CI.md)).

## Review checklist

- [ ] The migration is idempotent and has `ON CLUSTER` where needed.
- [ ] `schema/` and `schema.lock` were regenerated by `schema refresh`, not edited.
- [ ] Readers of a changed or dropped object were changed in the same pull request.
- [ ] Large backfills and table recreations have a plan: duration, stream pause,
      disk space.
- [ ] New views / MVs read only from their module and its dependencies.
- [ ] Contracts or scenarios cover new objects of public layers.
- [ ] CI passed: `lint --base-ref`, `check consistency`, `install`, `test`.
