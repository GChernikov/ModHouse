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
- **One authority.** A module the database has installed is judged by its own journal only: the
  previous migrator still remembers a migration that was rolled back since. The journal has
  checksums, so an edited migration is refused as `install` refuses it. `adopt.previous` tells
  names only; its guarantee is weaker and documented so.
- A partial dump is refused unless the database is at the migration of the lock it merges
  into: the objects it writes would else have the effect of migrations the lock does not claim,
  and an install would run those again.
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

A module with migrations excludes nothing: the boundary would claim the migration that
created the excluded object, and an install would record it and never create the object.
Finding which migration made which object was not attempted.

## A dictionary of another server (M1.4)

A `HOST` that is no loopback is not enough to call a source remote: the name of the
server itself is one. The server decides (`loading_dependencies_table`): a reference with a
foreign `HOST` is dropped from the graph unless the server records it. The prototype
decided by the text and lost the edge of a dictionary that reads its own server by name.

When the database of a *remote* source has the name of the dumped one, the first version
wrote the database variable there, as for a local source, and reported it. Reversed
(2026-12-14): a target with another name would read another database of the remote server,
and the lock would not show it. Such a source gets a variable of its own with the value of
the source, in the file and in the entry. In a place that cannot hold one (a query of a remote source, the
arguments of `remote()`) the dump is refused. Proven with two servers with different rows
(`TestPortableSecondServer`).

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

Renames in a fixed order (the lock first and last, `schema/` and `data/` between) with a rollback, and a directory that stays when the process
is killed between them. Not a transaction, and not promised as one. A command that loads
the module refuses it while the previous files are there, so nobody reads half a dump.
A `git`-like journal or a symlink switch would change the layout of a module.

The staging directory belongs to the process whose `mkdir` made it. A second writer is
refused and deletes nothing. A killed dump leaves the directory, which a person deletes: a
tool cannot tell a dead writer from a slow one.

## A source at rest

The catalog, the journal and the rows are separate reads. The contract is a database nothing
changes meanwhile, as a CI job builds one. Reading the catalog twice was considered: it
finds some races and would be taken for a guarantee.

## The parametrised dump is the only one

A dump without `--portable` wrote the values of its source over the variables of the files:
one forgotten flag lost them. `--portable` stays as an alias that does nothing;
`--portable=false` is an error, not a second algorithm. A raw dump was not added: nobody
needed one, `SHOW CREATE` gives it.

## Every replica

`schema install` counts the replicas of `system.clusters` and requires each to answer, by the number of
the replica and not by its host name, with `skip_unavailable_shards` off. The proof looks for
objects that should not be there on every replica too.

## Initial data

Found with Goose v3.29.0 (`goose_db_version`: `Int64`, `UInt8`, `Date`, `DateTime`;
`MergeTree`), and ClickHouse 25.5.11.15 and 26.10.30.10.

| Considered | Chosen | Why |
|---|---|---|
| CSV, as the fixtures of the tests | `JSONEachRow`, one line per row | tells NULL from an empty string and an empty table from no header; a diff shows rows |
| numbers as JSON numbers | quoted | other readers would lose digits |
| the format of the server by the native protocol | `formatRowNoNewline('JSONEachRow', …)` | the driver returns no text of a format; the function needs no right but `SELECT` |
| insert by `format(…)` or a temporary table | `INSERT … FORMAT JSONEachRow` with the rows in the statement | `format()` needs `CREATE TEMPORARY TABLE`; this needs `INSERT` only, and the query log holds the statement without the rows |
| order by the sorting key | by the bytes of the line | a key of `MergeTree` is not unique |
| floats | refused | the server reads the text of a float approximately by default |
| a manifest of its own | two fields in `schema.lock`, version 7 | an old release ignores an unknown field and would install empty tables; it refuses a version. Locks without rows stay at 6 |
| digest of the file | of the DDL and the file | a file and a DDL of two dumps do not fit |
| restore before the views | last, after the proof | the journal depends on nothing, and nothing may depend on it |
| allow a plain view over the table | any reference refused | a refreshable view may read through it |
| several shards | refused | a row does not tell its shard |

- **Limits: 10 000 rows, 4 MiB a table.** A journal has a row per migration: hundreds. Ten
  thousand leave an order of magnitude, and the rows stay one block and one statement, under
  what the server parses at once (10 MiB). A bigger table is a data set, which belongs to a
  backup.
- **Why these engines.** Each is the one a tool creates its journal with, by its source on
  2026-12-14: `MergeTree` Goose; `TinyLog` golang-migrate, by default; `ReplacingMergeTree` and
  `ReplicatedReplacingMergeTree` dbmate. `ReplicatedMergeTree` is the first one in a cluster.
  Only Goose was run.
- **Why these types.** Those journals, and that of the Liquibase extension, need `Int64`, `UInt8`,
  `UInt64`, `String`, `Nullable(String)`, `Date`, `DateTime` and `DateTime64`. The others have no
  code of their own but a name in a list and a setting for decimals, and the round trip test
  covers a wide integer, `Decimal`, `UUID`, `Enum` and arrays; leaving them out would save nothing.
- **The proof reads the rows back** with the same function, from each replica, and
  compares bytes. Not `count()`, and not the digest of the file: `"01"` in a file is 1 in the
  table. A wait of a minute is for replication only.
- **A fraction of a second before 1970** is read wrong by 25.5 and right by 26.10. Not refused by the
  dump: the install finds it.
- **Migrations of ModHouse and initial data** do not go together in a module. Its journal
  would record the migrations while the rows have no owner afterwards. `install` and the
  commands that make a scratch database refuse such a module instead of leaving the rows out.
- A row policy of the user that dumps hides rows from the dump, as from any reader.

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

## Simplifications considered and left out

- **The boundary of a dump by the planner of `install` and `adopt`.** It has the same checks, but
  it also expands the migrations that are not applied: a dump would need the values of their
  variables.
- **The checks of `data/` as a rule of `lint`.** A refused install would have the code
  `project_errors` instead of `artifact_refused`.
- **Every `.jsonl` in `data/` as generated**, like a `.sql` in `schema/`: a dump would delete a file
  of the author. The lock tells which ones are ours.
- **Not writing the database of a foreign source back** into the DDL before its variable: the entry
  of the lock keeps a masked value, so the variable would not reach it.

## Not done

`skip_if`, adapters for the journals of other tools, data that other objects read, a topology
transform, `--unless`, a diff of data, variables guessed from other objects, a
separate `schema verify` command: `schema install` proves against the lock and `diff`
against the source.
