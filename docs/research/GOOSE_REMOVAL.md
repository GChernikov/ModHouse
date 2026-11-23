# Removing goose from the migration engine

Decided 2026-11-13, before v0.1.0, and done the same day (`internal/runner`). The plan is
in ROADMAP ("Removing goose"); the guide for goose users is
[guides/FROM_GOOSE.md](../guides/FROM_GOOSE.md). "Today" below is the state before the
removal.

modhouse keeps goose's **file format** (`-- +goose Up`, `-- +goose Down`,
`StatementBegin/End`) and stops depending on `pressly/goose` to **run** the files: a
loop of its own executes the statements its lexer already found.

---

## What goose does in modhouse today

`internal/goose` (≈300 lines) creates a goose `Provider` per file and calls
`ApplyVersion` for one version. Everything around that call is modhouse's own:

| Work | Who does it |
|---|---|
| Which migrations are pending, in which order (modules by dependency, linear per module, the tail) | the plan of modhouse |
| Out-of-order guard | the plan (`OutOfOrderError`, `--allow-out-of-order`), rule `migration_order` in CI; goose's own check (`allowMissing`) is not on this path |
| Edited applied migrations | modhouse (checksum and content in the journal) |
| State | modhouse's journal (`modhouse_versions`, `modhouse_repeatables`); goose sees it through `journalStore`, a `database.Store` with stubs (`CreateVersionTable` does nothing, `ListMigrations` adds a fake version 0) |
| Splitting a file into statements | modhouse's lexer (`sqlfile.Statements`); `blocks.go` wraps every statement in its own `StatementBegin/End` block so that goose does not split again |
| `${NAME}` substitution | modhouse (`sqlfile.Prepare`); `-- +goose ENVSUB` lines are blanked |
| Transactions | none (`WithIsolateDDL`; ClickHouse has none) |
| Rollback, reapply planning, `NoDownError` | modhouse |
| **Executing the statements one by one and calling the store on success** | **goose** |

So goose is a loop over statements plus a store callback, reached through an adapter
that disables or works around the rest of it.

## Why not use goose more, as its predecessor does

The predecessor of modhouse calls `Provider.Up()` per module, lets goose read the files, find pending
versions in a `goose_db_version`-like table and guard the order, and uses goose
ENVSUB. modhouse moved each of these out of goose for a reason:

1. **Statement splitting.** goose ends a statement at a line whose last
   whitespace-separated word ends with `;`, ignoring words after one starting with `--`
   (`sqlparser.endsWithSemicolon`). It knows no string literals, `/* */`, `//` or `#`
   comments:

   | File | goose |
   |---|---|
   | `COMMENT 'step 1;` ⏎ `step 2'` | cuts inside the literal |
   | `/* step 1;` ⏎ `step 2 */` | cuts inside the comment |
   | `SELECT 1 // note;` | cuts at the comment |
   | `DROP TABLE a; DROP TABLE b;` | sends both as one query ("Multi-statements are not allowed") |
   | `… ORDER BY id; /* x */` | does not end the statement: glued to the next one |

   Validation and execution must see the same statements (H10, SERVER_FACTS
   "Addendum (2026-11-09)").
2. **Order across modules.** `Up()` works per module: an out-of-order version in the
   second module is found after the first module was applied. modhouse checks every
   selected module in the plan before the first DDL; versions are unique project-wide.
3. **A plan without executing.** `plan`, `install --dry-run` show every module, object
   and the tail; goose has `HasPending` / `Status` per provider only.
4. **Edited migrations, rollback as applied.** goose stores no checksum or content;
   modhouse detects an edited applied file and runs Down of the content as applied.
5. **Variables.** goose ENVSUB (`mfridman/interpolate`) reads the process environment,
   blanks unset variables and expands `$NAME`, `$$` and `${X:-default}`. Probed
   2026-11-13 with `CH_DB=prod`:

   | Input | interpolate (goose) | modhouse |
   |---|---|---|
   | `match(s, '^a$')`, `JSONExtract(j, '$.a')`, `'$1'` | error "Expected identifier" | unchanged |
   | `SELECT $$heredoc$$` | `$heredoc$` | unchanged |
   | `'$price'` | `''` | unchanged |
   | `'${KAFKA_BROKERS}'`, unset | `''`, silently | error before the run |
   | `${CH_DB:-dev}` | `prod` | error (no defaults) |

   `drone/envsubst` behaves the same on unset variables and `$$`.
6. **A journal, not a flag.** goose's model is applied / not applied (`is_applied`);
   modhouse records executed, bootstrap, rollback, reapply and failed events with error,
   duration, author and content (`status`, adopt, incidents).

Using goose more means bringing back 1–5. The remaining choice is between keeping the
thin use and dropping it.

## Why drop it

- **Less code, one split.** ≈300 lines (`blocks.go`, `journalStore`, `cause`,
  `debugHandler`, the provider set-up) become a loop of ≈100 over
  `sqlfile.Statements`; the second wrapping for someone else's parser disappears.
- **The failed statement in the journal.** goose reports a `PartialError` without a
  usable position through `ApplyVersion`; STATE_TABLES says a `failed` event has "no
  statement index". Our loop knows the index and the line of the statement that failed,
  which matters for a partially applied migration on a server without transactions.
- **No adapter contract.** The fake `database.Store` (stubs, a fake version 0) and its
  coupling to goose's Provider behaviour across goose releases go away.
- **Dependencies of a library.** goose brings `mfridman/interpolate`,
  `sethvargo/go-retry`, `go.uber.org/multierr` and the module graph of a dozen database
  drivers into every user's `go.mod` graph.

## What we lose and how it is covered

| Loss | Cover |
|---|---|
| "Statements run by a well-known library" | The driver runs them; the loop is sequential `ExecContext`. Covered by the integration tests (install, rollback, reapply, partial migrations), `TestPartialOnCluster`, e2e |
| Familiarity: "it is goose" | It already is not: own state tables, order, lock, out-of-order rule, repeatables, `schema/`. What users know of goose is the file format, which stays. [FROM_GOOSE.md](../guides/FROM_GOOSE.md) maps goose commands and behaviour to modhouse |
| Implicit goose behaviour | Listed and pinned by tests in the plan: an empty section is a no-op that is still recorded, the event is written after the last statement, Down without a section is refused by the plan (`NoDownError`) |
| A debug line per statement from goose | Logged by the loop (file, index, line, statement) |

## Alternatives considered

- **Keep goose as it is.** Works; nothing urgent. Rejected for the reasons above, not
  for a defect.
- **Use goose more (as the predecessor).** Rejected: regressions 1–5.
- **Support goose ENVSUB semantics.** Rejected: unset variables become `''` in
  production DDL, `$` in regular expressions and JSON paths fails, `$$` heredocs break,
  `schema refresh` cannot map defaults back to placeholders. Files written for goose
  with ENVSUB already work when their variables are `${UPPER_CASE}` and listed in
  `vars:`.
- **Replace the lexer with a parser library** (AfterShip/clickhouse-sql-parser, the
  only Go candidate; ClickHouse has no official Go parser). Rejected: files contain
  `${VAR}` before substitution, `schema refresh` needs byte offsets and comments, and a
  grammar that lags the server would refuse valid migrations.
