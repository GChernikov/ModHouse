# Placeholders by place: main, PR #16 and the branch compared

The branch `params` (ROADMAP, "v0.1 parametrisation") against `main` (`8fb7c27`) and the
branch of PR #16 (`2aca5a9`, on the same base), 2026-12-06. Measured, not estimated.

## The matrix

`TestRefreshParams` (`internal/engine/params_integration_test.go`), the same file in the
three trees, ClickHouse 26.8, single: 33 migrations of an object with placeholders while
the values of the refresh hide the change (two variables of one value, a variable equal
to a literal, a value the server normalises or hides). Each case is expected `ok` (the
file is what the migration means, a fresh install with other values equals the upgrade
with them, the lock matches, a second refresh keeps it verbatim) or `refused` (the
contract of the branch: a placeholder outside the places, a `CREATE … AS` of an object
with placeholders, a `RENAME COLUMN` of the column of a templated TTL, a hidden password
written as a value).

| Outcome | main | PR #16 | params |
|---|---|---|---|
| as expected | 8 | 12 | **33** |
| **silent**: refresh succeeds, the fresh install differs from the upgrade | **13** | **9** | **0** |
| refused where the branch writes the file right | 5 | 5 | 0 |
| a lock that does not match the fresh install with other values | 2 | 2 | 0 |
| a file that is not what the migration means, without a visible difference | 1 | 1 | 0 |
| right where the branch refuses (a placeholder in a column, a comment, a query) | 4 | 4 | 0 |

Silent on `main`: a placeholder to another of an equal value (`CREATE`, `CREATE OR
REPLACE`, `MODIFY SETTING`, `MODIFY TTL`), a placeholder to an equal literal (`CREATE`,
`MODIFY SETTING`, three `ALTER`s of one setting, a column added afterwards), a literal to
a placeholder, two settings in one `ALTER`, a setting the server normalises, `EXCHANGE` of
two templated tables, `CREATE … AS` of a templated table. PR #16 fixes the four of a full
`CREATE`; the nine others stay.

The price of the branch is the last row: four placeholders `main` handles in a column, a
comment or a query are refused; such a value goes into a setting, a named collection, a
dictionary or a `Distributed` table (MODULE_FORMAT, "Where a placeholder may stand").

On every environment of `ci-commit` (25.5 and 26.10, single, cluster, replicated, configs
`odd` and `eager`) the branch passes all 33.

## The code

`git diff --shortstat` against `8fb7c27`:

| | Go (no tests) | Tests | Docs |
|---|---|---|---|
| PR #16 (with its other changes: a stale lock, deferred refresh) | +170 −38 | +489 −17 | +88 −4 |
| params 1a + 1b (refresh) | +968 −547 | +915 −271 | +280 −99 |
| params 1a + 1b + 2 (with the portable dump) | +1424 −551 | +1111 −271 | +346 −102 |

Removed: `ddl.Template`, `ddl.TemplateAll` and the alignment (`internal/ddl/template.go`,
362 lines), `Origin.Placed`, `Unplaceable`, rule `alter_of_templated_object`. Added: the
recognition of places (`sqlfile.Places`, shared by the rule, refresh and the dump), the
places of the history, `ddl.Bind` / `ddl.LockEntry`, the portable dump. Refresh is not
smaller in lines: the recognition of places is explicit knowledge of the grammar where
the alignment was a general algorithm; what changed is that no step compares a value.

## The promises

- **main:** a placeholder in any string literal or setting value; put back by matching
  the values of the test server with the DDL; equal, empty or normalised values pick a
  wrong place without an error.
- **PR #16:** as `main`, and a full `CREATE` of a migration is taken from its statement,
  not from the comparison with the lock.
- **params:** a placeholder only in a place of its object; refresh writes it back by the
  place, whatever the values, or refuses before anything is installed, naming the file
  and the line; `schema dump --portable` writes the hidden secrets and the addresses as
  variables by the same places.
