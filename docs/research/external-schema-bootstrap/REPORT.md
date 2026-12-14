# A schema for another migrator: report

`schema/` and `schema.lock` made usable by a team that keeps its own migration tool:
ModHouse creates new databases with the journal of the tool in them, and the tool goes on from
there. Done on 2026-12-14 on top of `2c8e9b6`. Behaviour: [CLI.md](../../spec/CLI.md); how to use it:
[guide](../../guides/EXTERNAL_MIGRATOR.md).

| Document | What is in it |
|---|---|
| [DECISIONS.md](DECISIONS.md) | what was chosen and why |
| [TEST_MATRIX.md](TEST_MATRIX.md) | what is proven, by which test, where; what is not |
| [BENCHMARKS.md](BENCHMARKS.md) | times |
| [PILOT_RUNBOOK.md](PILOT_RUNBOOK.md) | how to try it on a private project |
| [RELEASE_PLAN.md](RELEASE_PLAN.md) | what to release, in which order |
| [STATUS.md](STATUS.md), [HANDOFF.md](HANDOFF.md) | state of the work; how to take it over |

## Decisions

| Part | Decision | Why |
|---|---|---|
| Fixes of the catalog dump | **GO** | they close silent errors that exist without the new commands |
| `schema render` | **GO** | run by the real client on four releases, equal to the source by the catalog |
| `schema install` | **GO** for a database one caller owns; **DEFER** for a shared start | there is no lock: two runs at once are unsupported |

| Initial data | **GO** for the journal of a migrator within its limits | Goose finds its migrations applied and runs the rest; the result equals a full run |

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
| A dump recorded an edited, half-run or rolled back migration as applied, or one whose object `dump.exclude` left out | refused |
| A partial dump put objects of a newer migration under an older boundary | refused |
| A dictionary of another server got the name of the new database, when both had one name | a variable of its own |
| A replica that did not answer, or had an object of its own, was passed over | an error |
| A dump without `--portable` wrote values over the variables of the files | there is one dump |
| `modhouse schema <unknown>` printed help with exit code 0 | exit code 1 |

## Cost

New: two commands (`schema render`, `schema install`), two keys (`dump.exclude`,
`objects.<name>.initial_data`), two error codes (`artifact_refused`, `target_not_empty`), version 7 of
`schema.lock` for modules with initial data. No new dependency, state table, scheduler or SQL
parser; `.golangci.yml` is unchanged.

## Limits

- `schema install` takes no lock, and only an empty database.
- `diff` cannot see a wrong password: the server hides it. Read the dictionary.
- The renames of a dump are not one transaction.
- `dump.exclude` acts on `schema dump` only.
- Initial data: one shard, a small table nothing references, readable in the repository.
- A false boundary written by an older dump is not detected: dump again.
- On small schemas the comparison after `schema install` costs more than parallel creation
  saves ([BENCHMARKS.md](BENCHMARKS.md)).
