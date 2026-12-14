# Release plan

The branch is one pull request. Merging and releasing need the decision of the owner.

## What changes for a user

- `schema dump` writes variables by default, where it wrote values and `'[HIDDEN]'`.
  `--portable` is accepted and changes nothing; `--portable=false` is a usage error.
- `schema dump` refuses cases it accepted before: a module with migrations and no journal that
  proves them, `--objects` at another migration than `schema.lock`, no
  `dump.database_var` when a file would name the database, two values
  of one variable. Each message says what to do.
- A `schema.lock` of an older dump may hold a false boundary: dump again.
- `modhouse schema <unknown>` exits with 1, not 0.
- The state tables are unchanged, and so is the lock, but for modules with initial data: their
  lock has version 7, which an older ModHouse refuses. Pin the version in CI.

## Not in this release

A lock for `schema install`, `dump.exclude` in `diff` and `schema refresh`, baselines of other
tools, data that other objects read. Each waits for a user who needs it.
