# Decisions

What was chosen while making `schema/` and `schema.lock` usable without the migrations
of ModHouse, and why. The behaviour itself is in [docs/spec/CLI.md](../../spec/CLI.md).

## The migration boundary of a dump (M1.1)

The lock of a catalog dump said that it includes every migration file of the module.
A database at migration 1 of 3 gave a lock with boundary 3; a fresh install from it
recorded all three as applied and created the schema of the first.

- The boundary comes from what proves it: the journal of the dumped database, else
  `adopt.previous`. Nothing proves it: the dump is refused.
- **`install` is not changed.** A lock without `migration` has a meaning already (a
  migration added after the schema runs after the bootstrap, `TestBootstrapStaleLockNoop`),
  and an install cannot tell an honest boundary from a false one. The place that lied was
  the dump.
- A partial dump keeps the boundary of the lock it merges into: it says nothing about the
  objects it does not read.
- Old locks stay valid. A false boundary written before this change is not detected:
  dump again.

## A base ref without the module (M1.2)

`schema refresh` with a base that lacks the module created the schema files, ran no
migration and wrote a lock claiming them all. Refused now when schema files and migrations
exist and no lock says which of them the files include. With a lock the boundary is the
author's statement, as everywhere else. Without `schema/` the migrations run, which is the
documented first refresh.

## `dump.exclude` (M1.3)

Read by `schema dump` only. `schema refresh` gets its objects from the migrations it
runs, so an exclusion there would hide an object a migration creates. An object that
references an excluded one is refused instead of being dumped broken.

## A dictionary of another server (M1.4)

A `HOST` that is no loopback is not enough to call a source remote: the name of the
server itself is one. The server decides (`loading_dependencies_table`): a reference with a
foreign `HOST` is dropped from the graph unless the server records it. The prototype
decided by the text and lost the edge of a dictionary that reads its own server by name.

When the database of a *remote* source has the name of the dumped one, the dump writes
the database variable there, as for a local source, and reports it (`source.db` in `kept`).
Not changed, because canonical DDL normalises both the same way and a lock would no
longer match its files; a report is enough to see it.

## Placeholders of the previous files (M1.5)

Kept by the address of their place, never by value.

| Considered | Chosen | Why |
|---|---|---|
| keep a literal of the previous file as the author's refusal to parametrise | no | a raw dump writes the same literal |
| accept a variable whose places have different live values | refuse, naming both | one value would silently win in the target |
| take the live value of a variable that stands alone, without a value in `vars` | yes | it is the value by definition; the output shows it |
| the same for an expression `${P}orders` | no, needs the value | splitting a value into parts is a guess |
| put a placeholder of a comment or of a view's query back | no, report `dropped` | there is no address for it, and a search by value is a guess |

`${N}` → `${M}` at equal values, `RENAME`, `EXCHANGE` and `CREATE … AS` are not followed:
the catalog does not show them. A renamed object starts as a new one. A refresh
from migrations keeps its provenance; none of this is used there.

## Publication of a dump (M1.8)

Four renames in a fixed order with a rollback, and a directory that stays when the process
is killed between them. Not a transaction, and not promised as one. A command that loads
the module refuses it while the previous files are there, so nobody reads half a dump.
A `git`-like journal or a symlink switch would change the layout of a module.

## `schema render` (M2)

- **One file, one session.** It starts with `USE` and `SET`. An executor that opens a
  session per statement would lose both; names qualified with the database would need the
  SQL of views and dictionaries to be rewritten.
- **Needs the target server**: the settings it knows, its macros and the objects of other
  databases are facts of the server. No offline mode.
- **No template with placeholders left.** Nobody needed one, and it would not be
  executable SQL.
- **The document has no hash of the file**: of a short secret it would be an oracle.
- **No `--skip-tag`**: a partial schema is not the one `schema.lock` describes.

## `schema install` (M3)

- Reuses the planner, the preflight and the scheduler of `install`. Nothing is created and
  dropped again.
- **Only an empty database**, on every replica, detached objects included. An equal
  object is refused too: telling a leftover of a failed run from a wanted object is a guess.
- **No lock.** A lock lives in a table of the target, which then is not free of state. The
  caller owns the database. Two runs at once are unsupported; the check that nothing
  else appeared catches some of them, not all.
- **The proof is the lock**: presence, definition, nothing else, equal on the replicas.
  It does not prove that the lock is what the source has; `diff` does.
- No `--parallel` flag: `install.parallel` exists.
- After the first statement every failure is `incomplete`; nothing is dropped.

## Not done

`skip_if`, baselines of other tools, seed data, a topology transform, a new lock format, a
separate `schema verify` command: `schema install` proves against the lock and `diff`
against the source.
