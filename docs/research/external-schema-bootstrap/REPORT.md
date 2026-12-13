# A schema for another migrator: report

`schema/` and `schema.lock` made usable by a team that keeps its own migration tool:
ModHouse creates new databases, the tool keeps its history. Done on 2026-12-13 on top of
`2c8e9b6`. Behaviour: [CLI.md](../../spec/CLI.md); how to use it:
[guide](../../guides/EXTERNAL_MIGRATOR.md).

| Document | What is in it |
|---|---|
| [DECISIONS.md](DECISIONS.md) | what was chosen and why |
| [TEST_MATRIX.md](TEST_MATRIX.md) | what is proven, by which test, where; what is not |
| [BENCHMARKS.md](BENCHMARKS.md) | times |
| [RELEASE_PLAN.md](RELEASE_PLAN.md) | what to release, in which order |
| [STATUS.md](STATUS.md), [HANDOFF.md](HANDOFF.md) | state of the work; how to take it over |

## Decisions

| Part | Decision | Why |
|---|---|---|
| Fixes of the catalog dump | **GO** | they close silent errors that exist without the new commands |
| `schema render` | **GO** | run by the real client on four releases, equal to the source by the catalog |
| `schema install` | **GO** for a database one caller owns; **DEFER** for a shared start | there is no lock: two runs at once are unsupported |

GO means ready for review and release as described, not proven in anyone's production.

## Silent errors found and closed

| Before | Now |
|---|---|
| A dump of a database at migration 1 of 3 wrote a lock that includes all 3; a fresh install recorded migrations it never ran | the boundary comes from the journal or `adopt.previous`, else the dump is refused |
| `schema refresh` against a base without the module did the same | refused |
| The journal of the other tool was dumped as part of the schema | `dump.exclude`; an object that references an excluded one is refused |
| A dictionary reading another server was taken for a reference to a local object of that name | the server's own dependencies decide |
| The files could name the source database without a word | refused without `dump.database_var`; what stays is listed in `kept` |
| A second portable dump lost the placeholders the author had put in | kept by their place; a conflict is refused |
| A dump killed halfway left a mix of old and new files | staged and renamed; a module with an interrupted dump is refused |
| `modhouse schema <unknown>` printed help with exit code 0 | exit code 1 |

## Cost

| | Added | Removed |
|---|---|---|
| Go, production | 1686 | 83 |
| Go, tests | 1390 | 27 |

New: two commands (`schema render`, `schema install`), one key (`dump.exclude`), two error
codes (`artifact_refused`, `target_not_empty`). No new dependency, lock format, state
table, scheduler or SQL parser; `.golangci.yml` and `architecture_test.go` are unchanged.
The largest new files are `internal/engine/schemaonly.go` and
`internal/engine/keepbindings.go`; the second is the part to simplify first if it grows.

## Limits

- `schema install` takes no lock, and only an empty database.
- `diff` cannot see a wrong password: the server hides it. Read the dictionary.
- The renames of a dump are not one transaction.
- `dump.exclude` acts on `schema dump` only.
- A false boundary written by an older dump is not detected: dump again.
- On small schemas the comparison after `schema install` costs more than parallel creation
  saves ([BENCHMARKS.md](BENCHMARKS.md)).
