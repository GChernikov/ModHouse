# For goose users

ModHouse supports Goose SQL migration files, so migrations written for goose move over
mostly as they are. Everything around the files differs: state, order, variables,
commands. This page maps what you know from goose to ModHouse. Moving a database that
goose manages today follows [MIGRATING.md](MIGRATING.md) (lay out modules, prove,
adopt).

---

## The file format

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
- `-- +goose ENVSUB ON|OFF` is ignored: substitution is always on, with ModHouse's rules
  (below).
- The last statement of a section needs no `;`.
- New migrations use ModHouse's own markers, `-- +modhouse up`, `-- +modhouse down`,
  `-- +modhouse statement begin` / `end`. The two families are not mixed in one file.
  There is no need to rewrite the markers of applied files: rewriting `-- +goose` as
  `-- +modhouse` is a cosmetic edit, which `install` accepts (the statements are
  compared token by token, [Module format](../spec/MODULE_FORMAT.md#versioned-migrations)),
  but every rewritten file is a change to review for nothing.
- A malformed marker stops every command before any statement, where goose may read the
  Down section as Up: `-- +goose Dwon`, `-- +Goose Down`, `-- + goose Down`,
  `# +goose Down`, a comment of only `goose down`.
- Go migrations are not supported: SQL only.

**Statements are split as the server reads them**: a `;` inside a string literal or a
comment (`--`, `//`, `# `, `/* */`) does not end a statement, and two statements on one
line are two statements. goose ends a statement at a line whose last word ends with
`;`, so the statements of a file goose ran split the same here; the reverse may not
hold. ModHouse supports goose SQL migration files, not all of goose: the markers it
ignores and the Go migrations are above, the state, order and variables below.

## Versions

- A version is a number of up to 14 digits, unique across the whole project (all
  modules) ([Module format](../spec/MODULE_FORMAT.md#versioned-migrations)). Sequential
  numbers (`00001_init.sql`) are kept as they are: versions compare as numbers, so new
  migrations named by a timestamp come after them.
- A migration is a file you create yourself; by convention it is named by the current
  UTC time: `$(date -u +%Y%m%d%H%M%S)_add_status.sql` (goose `create`).
- goose `fix` turns timestamps into sequential numbers for release; ModHouse keeps the
  timestamps. When the target branch has moved on, rename the files of your branch to
  versions above its latest: `lint --base-ref` and an out-of-order `install` name the
  version to exceed.

## Order

goose applies pending versions of one directory in order and refuses an older pending
version unless `-allow-missing`. ModHouse:

- applies modules in dependency order (`depends_on`), each module's migrations in
  version order;
- refuses an **out-of-order** pending migration (older than the latest applied one of
  its module) for **every** selected module before the first statement runs;
  `--allow-out-of-order` is for development databases;
- checks the order in CI before merge: `modhouse lint --base-ref origin/main` (rule
  `migration_order`).

## Variables

goose ENVSUB substitutes from the process environment. ModHouse substitutes `${NAME}`
from `vars` in `modhouse.yaml`, whose values may come from the environment:

```yaml
vars:
  KAFKA_BROKERS: "${KAFKA_BROKERS}"   # from the environment of the run
  TOPIC_PREFIX: "prod_"               # a constant
```

| In the file | goose ENVSUB | ModHouse |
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

- goose keeps `goose_db_version` (`version_id`, `is_applied`, `tstamp`). ModHouse keeps a
  journal, `modhouse_versions`: one event per change (executed, bootstrap, rollback,
  reapply, failed) with the module, file, checksum, content, error, duration and author
  (docs/spec/STATE_TABLES.md).
- ModHouse does not read `goose_db_version`. A database goose manages is taken over with
  `modhouse adopt` ([MIGRATING.md](MIGRATING.md)); after that goose must not run on it.
- An applied migration whose file changed is an error (`install` reports it as
  **edited**): goose does not notice. Fix it with a new migration, or with
  `modhouse reapply VERSION` where rollback is allowed.
- A failed migration is recorded as a `failed` event with the error, which names the
  statement (`statement 2 of 3 (line 14): …`); the statements before it stay applied (ClickHouse has no transactions). Write migrations with
  `IF [NOT] EXISTS` so that a rerun completes them.

## Commands

| goose | ModHouse |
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
  replica, a lock so that parallel deployments do not race.
- **Tests** of modules (`modhouse test`) and one CI command (`modhouse check`).
