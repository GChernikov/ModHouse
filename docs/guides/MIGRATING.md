# Moving an existing database to ModHouse

How to put a running ClickHouse schema under ModHouse, whether nobody manages it today or
another migration tool does. The idea: describe the schema as modules, prove that a
fresh install reproduces it, then let ModHouse **adopt** each environment. Adopting
records the state without changing a single object.

Only need to copy the schema to a new environment? See
[Portable schema export](PORTABLE_SCHEMA.md) instead; you can keep your migrator.

---

## 1. Lay out the modules

Decide which objects belong together and who owns them. A module per team or
domain is a good start: `core` for ingested data, `reports` on top of it, one per
integration. Create the directories:

```text
modhouse.yaml
modules/
  core/
  reports/
    module.yaml        # depends_on: [core]
```

A `prefix` (e.g. `reports__`) is worth having where names already share one. `schema dump`
takes only objects with the module's prefix, and the rule `module_prefix` keeps new
objects in line. A one-module project needs no `module.yaml`.

Set up `modhouse.yaml` for the real topology ([CONFIGURATION.md](CONFIGURATION.md)):
the connection, `topology`, and `vars` for every value
that differs between environments (database name, broker lists, topic prefixes,
credentials).

## 2. Dump the schema

`schema dump` writes `schema/` and `schema.lock` of a module from a live database. Before the
first run, configure the `dump` section. It turns environment-specific values back into
`${VAR}` placeholders ([CONFIGURATION.md](CONFIGURATION.md#dump)):

```bash
modhouse schema dump --module core --objects 'events*,users*'   # no prefix: select by pattern
modhouse schema dump --module reports                            # prefix reports__
```

- Run it against production, or a fresh copy of it, with the same ClickHouse version.
  `schema dump` only reads. The `schema.lock` it writes is what `adopt` later compares
  with production, and `SHOW CREATE` output can differ between ClickHouse versions.
- Dump before the module has migrations of its own. A database that another tool made does
  not show which migration files its schema includes, so a dump of a module with
  migrations is refused unless `adopt.previous` (below) tells which are applied.
- `schema dump` writes the passwords the server hides and the addresses of services as
  variables and lists them for `vars`; other values (topics, prefixes) are written as they
  are on the server. Rename the variables or add your own once: the next dump and
  `schema refresh` keep them by their place. Where the migrations of the previous tool
  write a literal, keep the literal: a refresh that replays them refuses a placeholder they
  do not write. Commit `schema/`
  and use that commit as the base of the next refreshes (`base_ref`): a refresh from an
  older base replays the migrations of the previous tool, writes the objects from them,
  and refuses a placeholder of `schema/` they write otherwise.
- To copy the schema to another environment without taking the source database over,
  follow [Portable schema export](PORTABLE_SCHEMA.md). It uses
  `schema dump`, target-specific variables and `install`; no adoption
  of the source is required.
- Objects of other modules (their `schema/`), ModHouse's state tables and `.inner*`
  tables are skipped. Tables of the old migrator are not: name them in `dump.exclude`.
- Files land in `schema/<object>.sql`; move them into folders as you like (folders do
  not change the order). `schema.lock` records what each object references, and an
  install creates every object after what it references, flows (Kafka MVs, refreshable
  views) last. Once the module has migrations, `schema refresh` proves that order on a
  scratch install and keeps the lock current.

## 3. Prove that a fresh install reproduces production

```bash
# a disposable ClickHouse with the production topology (a cluster of one for a cluster)
MODHOUSE_DSN=clickhouse://…@localhost:9000/dwh modhouse install
modhouse diff --source "$PROD_DSN" --target clickhouse://…@localhost:9000/dwh
```

`diff` compares the canonical DDL of both databases and shows a line diff per object:
the schema, not the data. Fix `schema/` (or the dump rules)
until the only differences are the ones you accept: typically the old migrator's own
table, which exists only on production. Then run `modhouse test` and write the first
contracts for the objects others rely on ([TESTING.md](TESTING.md)).

Commit `modhouse.yaml`, `modules/` and the CI pipeline. From now on CI proves every change
([CI](CI.md)).

## 4. Adopt every environment

```bash
modhouse plan --adopt        # what would be recorded; read-only
modhouse adopt
```

`adopt` refuses unless every object of `schema/` exists and matches `schema.lock`. It
creates the state tables (`modhouse_versions`, `modhouse_lock`), records all migration
versions as applied and runs `verify`. Your objects and their data are not touched; the
state tables are the only thing it writes. From then on ModHouse trusts that record:
adopt an environment only when its schema really is what `schema/` describes, after the
old tool has stopped (below) and with a backup of the environment as your usual
practice requires. A module without `schema/` but with migrations cannot be adopted: there
is nothing to compare with. An empty module (e.g. an integration without objects yet)
is adopted along.

Preconditions guard the takeover. They are queries that must return true, e.g. "the old
tool has applied everything":

```yaml
adopt:
  preconditions:
    - name: old migrator reached the freeze version
      query: "SELECT max(version) >= '20260301000000' FROM schema_migrations"
```

If deployments run `modhouse install` from the application's container entrypoint,
set `adopt.auto: true`. The first `install` on each environment then adopts
(preconditions, lock comparison, verify) and continues with any new migrations; later
runs are ordinary installs. On a cluster the lock makes sure that only one starting
container does it.

Adopt a staging copy first: adopt, `verify`, deploy again (nothing to do), apply one
new migration. Then go through the environments.

## From another migration tool

The steps above hold. In addition:

1. **Freeze the old tool.** Agree on the last version X of its migrations and stop
   adding new ones; a CI check in its migration directory helps. Changes that slip
   in between the dump and the last adoption are lost or fail the lock comparison.
2. **Align `schema/` with production at X** (steps 2–3).
3. **Guard with a precondition** on the old tool's version table (above). An
   environment that is behind X refuses adoption instead of being recorded wrongly.
4. **Keep the old table** as history. ModHouse never changes, truncates or drops tables
   that no module declares (`schema dump` and `diff` do read them; exclude it there).
5. **Port, don't replay.** The old migrations are not copied: `schema/` already
   contains their result. New changes are ModHouse migrations. Logic that the old tool
   computed at run time becomes `vars`, e.g. a `CLUSTER_HOST_COUNT` variable for an
   `insert_quorum` that was computed from the host list.
6. **Admin endpoints.** Tools that apply or roll back migrations through an HTTP API
   or console can call ModHouse instead:
   - list → `modhouse status --format json`
   - up → `modhouse install`
   - down → `modhouse rollback` (the latest applied migration) or `modhouse rollback --to
     VERSION` (every version newer than VERSION; an endpoint that takes the version to
     revert passes the one applied before it, from `status --format json`)

   Rollback needs `allow_rollback: true` and migrations with a Down section. The old
   tool's migrations are not in ModHouse, so they cannot be rolled back through it.
7. Remove the old tool after every environment has been adopted.

### Without a freeze: a migration for each of the old tool's

When the old tool keeps getting migrations while the environments switch one by one, or
the environments are at different versions of it, mirror it instead of freezing it:

1. The old tool's history before some base (a squashed dump, an archive) is one ModHouse
   migration, the first of its module, with every name of that history as an alias:
   it is done only where the old tool applied all of them.
2. Every migration of the old tool after the base is one ModHouse migration, in the same
   order within a module, its name in the old tool as alias:
   `-- +modhouse alias <name>` ([MODULE_FORMAT.md, "Aliases"](../spec/MODULE_FORMAT.md#aliases)); a new migration of the old
   tool gets its ModHouse twin in the same change. A check in the repository that every
   migration of the old tool has exactly one alias keeps them paired: ModHouse does not
   read the old tool's files.
3. `adopt.previous` lists what the old tool applied:

   ```yaml
   adopt:
     auto: true
     previous: "SELECT version FROM schema_migrations"
   ```

   The query returns what is applied **now**. A tool that records a rollback as a row
   with a flag, not by deleting the row, needs the latest row of each version, and its
   own rows (a base record) left out, or a migration rolled back would be recorded as
   applied. `WHERE is_deleted = 0` alone is not enough even on a `ReplacingMergeTree`:
   merges run when they run and never across partitions, so both rows of a version may
   stay. Take the latest row yourself:

   ```yaml
   previous: >
     SELECT version FROM migration_history
     WHERE version != 'base'
     GROUP BY version HAVING argMax(is_deleted, applied_at) = 0
   ```

   On a cluster whose history is sharded, read the `Distributed` table: one host holds
   only its part.

   On the first `install` of an environment ModHouse records the migrations the old tool
   applied, executes the others and compares the result with `schema.lock` ([CLI.md](../spec/CLI.md),
   "adopt"). It refuses before any change when the old tool applied a migration that has
   no twin or left a gap.
4. Ship the switch in a release without new migrations: the environments it reaches are
   at the head, and the comparison runs before anything is changed.
5. Once ModHouse ran on an environment, the old tool must not: it does not see what
   ModHouse executed. The migrations ported with their Down sections roll back through
   ModHouse, the old tool's included.

### From Goose or a Goose-based layout

Choose the takeover procedure above based on whether you can freeze Goose. With a
freeze, you can use an `adopt.preconditions` query against `goose_db_version` to check
that Goose reached the freeze version. Without a freeze, configure `adopt.previous`
to return the Goose migrations that are currently applied. Give the corresponding
ModHouse migrations matching aliases. ModHouse tracks its own history in `modhouse_versions`.
Stop running Goose against an environment after ModHouse takes it over.

If you are porting SQL files, see [From Goose](FROM_GOOSE.md) for file format,
versioning, and variable substitution.

If the project already has `schema/` next to its migrations, check it against
production with step 3. Running `modhouse schema refresh` once rewrites it in the
`SHOW CREATE` format that later refreshes keep.
