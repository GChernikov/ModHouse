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
modhouse schema dump --module core      # every object no other module declares
modhouse schema dump --module reports   # with the prefix reports__: only its objects
```

- Where the names share no prefix, the files say which module an object belongs to. Split
  the database in three steps, while nothing changes its schema:
    1. dump everything into one module (`core`);
    2. create the other modules, move the files of their objects from
       `modules/core/schema/` to `modules/reports/schema/`, and set `depends_on`;
    3. dump every module again: each takes the objects its files declare, and ModHouse
       writes both `schema.lock` files. Do not edit those by hand.

  The variables of a moved object keep the names of its first module (`${core.names.source.host}`);
  rename them in the file if you like, the next dump keeps what you write. An object no
  file declares yet goes to the module dumped first: dump `core` first, or move its file.
- Run it against production, or a fresh copy of it, with the same ClickHouse version.
  `schema dump` only reads. The `schema.lock` it writes is what `adopt` later compares
  with production, and `SHOW CREATE` output can differ between ClickHouse versions.
- Values that differ between environments (brokers, topics, groups, dictionary
  sources) become `${…}` placeholders, and a password ClickHouse hides becomes a
  required one: the dump lists them ([CLI.md](../spec/CLI.md#portable-dump)). Give them
  values in `vars`, rename them as you like: the next dump keeps what you write.
  Commit `schema/` and use that commit as the base of the next refreshes (`base_ref`).
- To copy the schema to another environment without taking the source database over,
  follow [Portable schema export](PORTABLE_SCHEMA.md). It uses
  `schema dump`, target-specific variables and `schema install`; no adoption
  of the source is required.
- Objects of other modules (their `schema/`), ModHouse's state tables and `.inner*`
  tables are skipped. The journal of the old migrator is not: leave it out with
  `dump.exclude` ([CONFIG.md](../spec/CONFIG.md)), which `diff` then does not compare
  either.
- Files land in `schema/<object>.sql`; move them into folders as you like (folders do
  not change the order). `schema.lock` records what each object references, and an
  install creates every object after what it references, flows (Kafka MVs, refreshable
  views) last. Once the module has migrations, `schema refresh` proves that order on a
  scratch install and keeps the lock current.

## 3. Prove that a fresh install reproduces production

```bash
# a disposable ClickHouse with the production topology (a cluster of one for a cluster)
MODHOUSE_DSN=clickhouse://…@localhost:9000/dwh modhouse schema install
modhouse diff --source "$PROD_DSN" --target clickhouse://…@localhost:9000/dwh
```

`diff` compares the canonical DDL of both databases and shows a line diff per object:
the schema, not the data. Fix `schema/` (or the dump rules)
until the schemas match (exclude the old migrator's journal with `dump.exclude`).
For a cluster this compares the catalogs of the connected servers, not all replicas. Then run `modhouse test` and write the first
contracts for the objects others rely on ([TESTING.md](TESTING.md)).

Commit `modhouse.yaml`, `modules/` and the CI pipeline. From now on CI proves every change
([CI](CI.md)).

## 4. Adopt every environment

```bash
modhouse plan --adopt        # what would be recorded; read-only
modhouse adopt
```

`adopt` is a baseline-only operation. At the baseline commit every adopted module
has no ModHouse migration files, and its snapshot has migration boundary 0.
It verifies the declared schema against `schema.lock` and checks replica placement
before recording adoption as version 0 in ModHouse's state tables
(`modhouse_versions`, `modhouse_lock`). It does not import migration versions
from another tool. Your objects and their data are not touched; the state tables
are the only thing it writes. Stop the old tool before adoption (below) and
take a backup as your usual practice requires. An empty module (e.g. an integration
without objects yet) is adopted along.

Preconditions guard the takeover. They are queries that must return true, e.g. "the old
tool is exactly at the agreed baseline":

```yaml
adopt:
  preconditions:
    - name: old migrator reached the freeze version
      query: "SELECT max(version) = '20260301000000' FROM schema_migrations"
```

The equality example is for an append-only, strictly linear journal. If the old tool
supports gaps, rollbacks or checksums, verify its exact expected applied state with
the project’s own checks. Never accept an environment ahead of the freeze version.

`install` never takes a database over: run `modhouse adopt` once on each environment,
at the baseline commit, before deployments run `install` (from the application's
container entrypoint, say). An `install` on a database that has the schema and no state
tables stops and suggests `adopt`.

Adopt a staging copy first: adopt, `verify`, deploy again (nothing to do). Add the first
ModHouse migration only after the baseline commit, run `schema refresh` and `check`
against that commit, and deploy the new revision. Existing environments run only
pending ModHouse migrations; fresh ones install the latest snapshot, record the
versions it includes and apply any later migrations. The previous tool's history is
not replayed and cannot be rolled back by ModHouse. Adopt all existing environments
at the baseline commit before deploying the new revision.

## From another migration tool

The steps above hold. In addition:

1. **Freeze the old tool.** Agree on the last version X of its migrations and stop
   adding new ones; a CI check in its migration directory helps. Changes that slip
   in between the dump and the last adoption are lost or fail the lock comparison.
2. **Align `schema/` with production at X** (steps 2–3).
3. **Guard with a precondition** on the old tool's version table (above). An
   environment that is behind or ahead of X must refuse adoption.
4. **Keep the old table** as history. ModHouse never changes, truncates or drops tables
   that no module declares; `dump.exclude` keeps it out of `schema dump` and `diff`.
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

Not ready to freeze it? Keep it, and keep the schema it gives in ModHouse as a snapshot:
[Use ModHouse with an external migrator](EXTERNAL_MIGRATOR.md).

### From Goose or a Goose-based layout

Freeze Goose as above: an `adopt.preconditions` query against `goose_db_version` checks
that Goose reached the freeze version. ModHouse tracks its own history in
`modhouse_versions`; it does not read Goose's. Stop running Goose against an environment
after ModHouse takes it over.

If you are porting SQL files, see [From Goose](FROM_GOOSE.md) for file format,
versioning, and variable substitution.

If the project already has `schema/` next to its migrations, check it against
production with step 3. Running `modhouse schema refresh` once rewrites it in the
`SHOW CREATE` format that later refreshes keep.
