# Release plan

Each step needs the decision of the owner.

1. **The fixes of the dump**: commit `c713d48` and the dump part of `3006c2f`. They stand
   alone and are the smallest useful release. `c713d48` itself passed lint and the unit tests
   only; the full tree passed the CI. Run `ci-commit` on it before releasing it alone.
2. **`schema render` and `schema install`**: commit `cbf8295`.

Two pull requests in this order, or one of the whole branch.

## What changes for a user

- `schema dump` refuses cases it accepted before: a module with migrations and no journal,
  `--portable` without `dump.database_var` when a file would name the database, two values
  of one variable. Each message says what to do.
- A `schema.lock` of an older dump may hold a false boundary: dump again.
- `modhouse schema <unknown>` exits with 1, not 0.
- The lock format and the state tables are unchanged.

## Not in this release

A lock for `schema install`, `dump.exclude` in `diff` and `schema refresh`, baselines of other
tools, seed data. Each waits for a user who needs it.
