# For goose users

modhouse reads goose's SQL file format, so migrations written for goose move over
mostly as they are. Everything around the files differs: state, order, variables,
commands. This page maps what you know from goose to modhouse. Moving a database that
goose manages today follows [MIGRATING.md](MIGRATING.md) (lay out modules, prove,
adopt).

---

## The file format: read as it is

```sql
-- +goose Up
ALTER TABLE orders ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS status String;

-- +goose Down
ALTER TABLE orders ON CLUSTER '{cluster}' DROP COLUMN IF EXISTS status;
```

- `-- +goose Up` is optional: a file without it is all Up.
- `-- +goose Down` is optional. Without it the migration cannot be rolled back.
- `-- +goose StatementBegin` / `StatementEnd` work as in goose: the block is one
  statement.
- `-- +goose NO TRANSACTION` is ignored: ClickHouse has no transactions, every statement
  runs on its own.
- `-- +goose ENVSUB ON|OFF` is ignored: substitution is always on, with modhouse's rules
  (below).
- The last statement of a section needs no `;`.
- Keep your goose files as they are: rewriting a marker changes the checksum, and an
  applied migration would count as edited. New migrations use modhouse's own markers,
  `-- +modhouse up`, `-- +modhouse down`, `-- +modhouse statement begin` / `end`. The two
  families are not mixed in one file.
- A malformed marker stops every command before any statement, where goose may read the
  Down section as Up: `-- +goose Dwon`, `-- +Goose Down`, `-- + goose Down`,
  `# +goose Down`, a comment of only `goose down`.
- Go migrations are not supported: SQL only.

**Statements are split as the server reads them**: a `;` inside a string literal or a
comment (`--`, `//`, `# `, `/* */`) does not end a statement, and two statements on one
line are two statements. goose ends a statement at a line whose last word ends with
`;`, so a file that worked with goose works here; the reverse may not hold.

## Versions

- A version is a number of up to 14 digits, `YYYYMMDDHHMMSS_description.sql` for the
  migrations modhouse creates, unique across the whole project (all modules).
  Sequential numbers (`00001_init.sql`) are kept as they are: they are older than every
  timestamp, so new migrations come after them.
- A migration is a file you create yourself, named by the current UTC time:
  `$(date -u +%Y%m%d%H%M%S)_add_status.sql` (goose `create`).
- goose `fix` turns timestamps into sequential numbers for release; modhouse keeps the
  timestamps. When the target branch has moved on, rename the files of your branch to
  versions above its latest: `lint --base-ref` and an out-of-order `install` name the
  version to exceed.

## Order

goose applies pending versions of one directory in order and refuses an older pending
version unless `-allow-missing`. modhouse:

- applies modules in dependency order (`depends_on`), each module's migrations in
  version order;
- refuses an **out-of-order** pending migration (older than the latest applied one of
  its module) for **every** selected module before the first statement runs;
  `--allow-out-of-order` is for development databases;
- checks the order in CI before merge: `modhouse lint --base-ref origin/main` (rule
  `migration_order`).

## Variables

goose ENVSUB substitutes from the process environment. modhouse substitutes `${NAME}`
from `vars` in `modhouse.yaml`, whose values may come from the environment:

```yaml
vars:
  KAFKA_BROKERS: "${KAFKA_BROKERS}"   # from the environment of the run
  TOPIC_PREFIX: "prod_"               # a constant
```

| In the file | goose ENVSUB | modhouse |
|---|---|---|
| `${NAME}`, defined | value | value (escaped inside a string literal) |
| `${NAME}`, not defined | `''`, silently | error before anything runs |
| `$NAME` | value | left as is |
| `${NAME:-default}`, `${NAME:?}` | supported | error: put the default in `vars` |
| `${lower_case}` | value | error: names are `^[A-Z][A-Z0-9_]*$` |
| `$$` | `$` | left as is (`$$heredoc$$` stays) |
| `$${` | `${`… | `${` literally, not substituted |
| `'^a$'`, `'$.path'`, `'$1'` | error "Expected identifier" | left as is |

A goose file with ENVSUB works unchanged when its variables are upper case and listed
in `vars`.

## State

- goose keeps `goose_db_version` (`version_id`, `is_applied`, `tstamp`). modhouse keeps a
  journal, `modhouse_versions`: one event per change (executed, bootstrap, rollback,
  reapply, failed) with the module, file, checksum, content, error, duration and author
  (docs/spec/STATE_TABLES.md).
- modhouse does not read `goose_db_version`. A database goose manages is taken over with
  `modhouse adopt` (MIGRATING.md); after that goose must not run on it.
- An applied migration whose file changed is an error (`install` reports it as
  **edited**): goose does not notice. Fix it with a new migration, or with
  `modhouse reapply VERSION` where rollback is allowed.
- A failed migration is recorded as a `failed` event with the error, which names the
  statement (`statement 2 of 3 (line 14): …`); the statements before it stay applied (ClickHouse has no transactions). Write migrations with
  `IF [NOT] EXISTS` so that a rerun completes them.

## Commands

| goose | modhouse |
|---|---|
| `goose up` | `modhouse install` (also schema objects and the tail; `modhouse plan` shows it first) |
| `goose up-to VERSION` | `modhouse install --to VERSION` (pending migrations up to and including VERSION, every module) |
| `goose up-by-one` | none: `install --to` the next version |
| `goose down` | `modhouse rollback` (the latest applied migration; `--module M`) |
| `goose down-to VERSION` | `modhouse rollback --to VERSION` (VERSION stays applied; every module, `--module M` for M and the modules that depend on it) |
| `goose redo` | `modhouse reapply VERSION` (Down of the content as applied, then Up of the current file) |
| `goose reset` | none |
| `goose status`, `goose version` | `modhouse status` |
| `goose create NAME sql` | a file `$(date -u +%Y%m%d%H%M%S)_NAME.sql` (see Versions) |
| `goose fix` | none: rename the files (see Versions) |
| `goose validate` | `modhouse lint` (project errors and rules with levels, `--base-ref` for the order) |
| `-dir` | `modules_dir` in `modhouse.yaml` |
| driver and DSN arguments, `GOOSE_DBSTRING` | `connection` in `modhouse.yaml`, `--dsn`, `MODHOUSE_DSN` |

`rollback` and `reapply` run only where `allow_rollback: true` (off by default: set it
for development and staging, not production).

## What goose does not have

- **Modules** with `depends_on`, prefixes and public objects, in one project.
- **`schema/` and `schema.lock`**: the current schema as files; a fresh database is
  installed from them, not by replaying every migration; `modhouse check consistency`
  proves that `schema(base) + migrations == schema(HEAD)`.
- **Cluster awareness**: `ON CLUSTER` checks, macros, `verify` of objects on every
  replica, a Keeper lock so that parallel deploys do not race.
- **Tests** of modules (`modhouse test`) and one CI command (`modhouse check`).
