# Review of the rules (2026-11-29)

Every check of modhouse, reviewed before the Rules page is written (ROADMAP, S, "The
owner's notes of 2026-11-29"). For each: what failure it prevents, whether it is worth
having, at which level and in which command it belongs, whether its check reduces to a
query of SQL, and where it helps. Nothing here changes behaviour by itself.

**Where a check can run.** `lint` reads files and `schema.lock` only (seconds, no
server: a pre-commit hook, the first job of CI). `check` adds a scratch install on a
server (`check consistency`, the tests). A rule never runs in `install`: it never stops
a deploy. **As SQL** says whether the check could be a query of the system tables of a
scratch install (`system.tables`, `system.columns`, `system.query_log`, …) instead of
code: "yes" for a fact the server keeps, "no" for a fact of the files or of git (a
statement, a section marker, the history of a branch), "partly" when the server keeps
half of it. This matters for the own rules of v0.2: a rule that is a query is a rule a
project can write itself.

## Project errors (always on, no level)

What is certain to fail or to give a wrong result. They are facts of the files, so
none of them is a query; all of them stay.

| Check | Prevents | Verdict |
|---|---|---|
| `section_markers` | a mistyped `-- +goose Down` that runs Down as Up | keep |
| `unclosed_quote_or_comment` | a statement that fails in the middle of a deploy (code 62) | keep |
| `module_graph` | an unknown dependency, a cycle, two modules of one name | keep |
| `schema_lock` | a lock that does not list the objects of `schema/` (an install that misses one) | keep |
| `migration_names` | a file that is not a migration taken for one, or skipped | keep |
| `unique_versions` | two migrations of one version, which the journal and the order of a run cannot tell apart | keep |
| `migration_aliases` | an alias that names two migrations | keep |
| `file_object_name` | a file that creates another object than its name says (refresh writes the wrong file) | keep |
| `module_prefix` | an object of a prefixed module without the prefix (verify cannot tell whose it is) | keep |
| `variables` | a `${VAR}` undefined or malformed: the statement runs with an empty value | keep |
| `unique_object_names` | one name in two modules or files: the second `CREATE IF NOT EXISTS` does nothing | keep |
| `no_set` | a `SET` that reaches another statement of the pool, or none | keep |
| `module_objects` | an exception without a reason, a placement the topology cannot give | keep |

## Rules of the migrations

| Rule | Prevents | Level (default → advice) | As SQL | Helps |
|---|---|---|---|---|
| `migration_order` | a migration of a branch older than one already merged: `install` refuses it (exit 2) wherever the newer one ran, and the deploy stops | error | no (git) | several branches on one module |
| `schema_lock_current` | a forgotten `schema refresh`, found without a server | error | no | always; cheap, before `check` |
| `destructive_change` | a dropped table or column, a `TRUNCATE`, a table created again, merged without a word of why | error | no | review of every pull request |
| `idempotent_ddl` | a re-run after a failure that fails on what the first run made (no transactions) | error | no | every deploy that can fail in the middle |
| `non_idempotent_statement` | a `RENAME`, `EXCHANGE` or `INSERT` that a re-run repeats | warning | no | a backfill or a swap in a migration |
| `empty_migration` | a migration journaled as applied that did nothing | warning | no | rare; cheap |
| `file_encoding` | bytes that are not UTF-8 stored in a literal | warning | no | rare; cheap |
| `hidden_secret` | `'[HIDDEN]'` from a dump stored as the password | error | no | a takeover by `schema dump` |
| `alter_of_templated_object` | a placeholder that `schema refresh` cannot put back | error | no | a templated object changed |
| `rename_of_view_source` | inserts lost with no error after a `RENAME` of a table views fire on | error | partly (`fires_on`) | a rename of a source |
| `materialize_after_add` | an index or projection that covers only the new parts | warning | no | an index added to a large table |
| `down_roundtrip` | a Down that does not bring the schema back | warning | yes (columns before and after) | projects that roll back |

Notes:

- **`hidden_secret` stays a rule,** although no project means `'[HIDDEN]'`: the server
  executes the statement, and "what the server can execute is a rule" (DESIGN.md,
  "Validation rules"; `file_encoding` was decided the same way). A project error has no
  exception either, so a rare literal of that text would be refused for good. At
  `error` it already fails `lint` and `check`.
- **`alter_of_templated_object` guards a limit of modhouse,** not of the model: it
  exists because `schema refresh` puts placeholders back by position. It stays while
  the limit stays; the Rules page says so plainly.
- **`empty_migration` and `file_encoding`** are rare, but each costs nothing and finds
  a real mistake; they stay warnings.

## Rules of the cluster and of streams

| Rule | Prevents | Level | As SQL | Helps |
|---|---|---|---|---|
| `on_cluster` | a statement run on one replica of a cluster | error (cluster topology only) | no | every cluster without a Replicated database |
| `one_view_per_stream` | views of one stream that miss the backlog on a fresh install, or what the others consumed meanwhile | warning | yes (`system.tables`: views per source) | Kafka and other lazy sources |
| `mv_on_replace_rmv` | a view on the target of a refreshable view that receives nothing | error | yes (`system.tables`) | refreshable views |
| `duplicate_stream_group` | two Kafka tables of one topic and group that silently share the messages | warning | yes (`engine_full`) | several Kafka tables |
| `dict_query_qualified` | a dictionary that loads only for a user whose default database matches | warning | no (the canonical DDL drops the database) | dictionaries with a `QUERY` |

Notes:

- **`dict_query_qualified`** finds a dictionary that works on the machine of its author
  and fails elsewhere. It stays a warning: the defaults in the code stay quiet for a
  takeover of an existing schema (ROADMAP, S), and a project whose dictionaries are
  read by several users sets `error`. The Rules page says so.

## Rules of the boundaries of modules

| Rule | Prevents | Level | As SQL | Helps |
|---|---|---|---|---|
| `module_visibility` | an `exposes` or an `objects` entry that names what the module does not own | error | no (config) | always |
| `no_foreign_writes` | a module that changes the objects of another | error | no (statements) | several teams |
| `module_dependencies` | a read of an object of an undeclared module, or of one not exposed | error, in `modhouse test` | **yes** (it already reads the server) | several teams |

All three stay: they are the core of ownership. `module_dependencies` is the model of
a rule that is a query: it reads the dependencies the server reports after the install.

## Rules of the data model (off by default)

| Rule | Prevents | Level advice | As SQL | Helps |
|---|---|---|---|---|
| `naming` | names that do not say what an object is | error in a new project | no (names, patterns) | a project with conventions |
| `layer_order` | a read against the direction of the data (a mart read by raw) | error | partly (the references are the server's, the layers come from the config and the names) | a project with layers |
| `aggregate_target` | an aggregation into a plain MergeTree: the rows of one key are never merged | error | yes (`system.tables`: engine of the target; the lock: `aggregates`) | every incremental aggregation |
| `stream_consumed` | a stream nobody reads: its messages pile up | error | yes (`system.tables`: views of the source) | streams |
| `stream_errors` | a broken message that stops the stream, or one dropped and kept nowhere | error | yes (`engine_full` settings) | streams |
| `single_writer` | two views that write one table and mix its rows | error with `scope: raw`, warning with `all` | yes (`system.tables`: views per target) | raw tables of streams |
| `unread_objects` | a table built and read by nothing | warning | partly (applications read unseen) | a growing model |
| `public_documented` | a public object or column without a `COMMENT` | error | yes (`system.tables.comment`, `system.columns.comment`) | objects that applications read |
| `public_tested` | a public object no contract checks | error | yes (`system.query_log`) | objects that applications read |
| `public_contract` | a public column dropped, renamed or retyped without a word | error | yes (`system.columns` before and after) | objects that applications read |

Notes:

- **`single_writer` with `scope: all`** is noisy where views of several sources write
  one table on purpose (a union); each such table needs an exception. With `scope: raw`
  it holds a fact that is never on purpose. `examples/starter` and `examples/shop` keep
  `all`: a new project has no union yet, and an exception says why when one comes. The
  Rules page explains `scope: raw` for a project with many unions.
- **`unread_objects`** cannot see the application, so every table an application reads
  needs an exception or a public layer. Useful, but a warning by nature.

## What follows

1. **Every check is worth keeping.** None was found to guard nothing; the weakest
   (`empty_migration`, `file_encoding`) cost nothing.
2. **No level changes.** The candidates (`hidden_secret` as a project error,
   `dict_query_qualified` at `error`, `single_writer` with `scope: raw` in the starter)
   were dropped on review, for the reasons in the notes above.
3. **Half of the checks are queries of the system tables** of a scratch install: the
   model checks, the stream checks, `module_dependencies`, `public_*`. This confirms the
   direction of v0.2 already recorded (ROADMAP, "Own rules as configuration": a rule as
   a SQL file, every row a violation; the checks of the model were rewritten in SQL
   there as a probe).
4. **The Rules page** takes from here, per rule, "why" (the failure it prevents), where
   it runs and when it helps; the levels stay in `RULES.md` with their test.
