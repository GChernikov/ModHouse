# How schema refresh works

What [`schema refresh`](CLI.md#schema-refresh) does after it has installed the base and
run the new migrations in a scratch database: how it writes each file, and what it
proves before it writes anything. The command itself, its flags and what it needs are
in its card.

<picture>
  <source media="(max-width: 700px)" srcset="../assets/diagrams/schema-consistency-narrow.svg">
  <img src="../assets/diagrams/schema-consistency.svg" alt="Schema refresh derives the schema from the base and new migrations in scratch database A, installs it in scratch database B, and compares the objects.">
</picture>

The diagram shows the central schema-equivalence proof at a high level.
The full refresh also validates the object graph, the generated bindings and the
installation order before publishing the generated files.
`check consistency` compares the two paths using the current project schema
without regenerating it.

In short:

- **before the dump**, [the object graph](#the-object-graph) is proven against the
  server;
- **the files** are written [from the history](#files-from-the-history) of each object:
  an unchanged one is kept verbatim, a changed one comes from the statement that defined
  it;
- **after the dump**, [the proof](#the-proof) installs the written files using their
  new locks in a second scratch database and compares them with the history;
- **finally**, [the order of the lock](#the-order-of-the-lock) is proven by dropping
  the refreshed objects in reverse of that executed install plan.

A failure of any of them fails the refresh, and nothing is written.

The effective session settings `create_if_not_exists` and
`ignore_drop_queries_probability` must be zero on the scratch connections:
otherwise successful DDL can be skipped without an explicit guard in the SQL.
Refresh refuses these settings rather than silently overriding them. This is a
necessary condition for lexical history, not a proof of arbitrary server-side behavior.

The SQL executed in scratch must retain the Up statement boundaries, statement
kinds, tracked DDL targets, ALTER command kinds and parameterizable addresses
of the source after variable substitution. The configured database variable
may resolve to the scratch database.
For example, a setting placeholder may not expand to two assignments. Refresh
refuses such changes before executing that file. Ordinary install is unchanged.

## The object graph

**The object graph is proven before the dump**
([DESIGN.md, "Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)).
Every problem is listed, and refresh fails (exit 2) before writing anything.

**Objects and files:**

- **an object the database does not list:** a schema file whose `CREATE` ran and left
  nothing in `system.tables`, such as a function or a global object. ModHouse manages
  the objects of the database;
- **a schema file with no object behind it:** neither the schema of `REF` nor a
  migration creates it. A new object of an installed module needs a migration that
  creates it; refresh then writes its file.

**References:**

- **references the graph cannot see** are refused at their line of the schema file: a
  dictionary or Join table named by an expression (`dictGet(concat('d_', 'a'), …)`,
  `currentDatabase() || '.d'`), a `Merge` engine or `merge()`, `remote()`,
  `remoteSecure()`, `cluster()`, `clusterAllReplicas()`. The fix is a literal name, or
  the object declared opaque (`opaque: true` in `objects` of its module.yaml,
  [MODULE_FORMAT.md](MODULE_FORMAT.md)), which makes it an initiator;
- **the server's own records** must be found by the scan: `loading_dependencies_*`, the
  tables an MV fires on (`dependencies_*`), `target_table` (26.8+), and the tables a
  `DESCRIBE (SELECT …)` of every view and MV logs in `system.query_log` (transitive;
  parameterised views, as `system.tables.parameterized_view_parameters` names them, are
  not probed). From 26.11 the server shows the argument of a call of a parameterised view
  as `'[HIDDEN]'` (`pv(n = '[HIDDEN]')`): the `DESCRIBE` gives each one the default value
  of the type of its parameter (`defaultValueOfTypeName`). That the tables a query reads
  do not depend on that value is a guess, checked for the cases in SERVER_FACTS, not a
  fact of the server (docs/research/GUESSES.md, K23). A view whose `SELECT` fails with those values (`intDiv(10, {n:UInt64})`),
  or calls a view of another database with a hidden argument, is not probed, and its
  references stay unconfirmed (warning `probe_reads_skipped`). A name the scan finds that does not exist, such as a
  dictionary, a `TO` target or a table the server qualifies with the database (a view
  over a dropped table: the server qualifies every table of a view's query, never a
  CTE, so an unqualified name that is no object is not one), is a problem too;
- **an MV that fires on no table:** it reads objects of the database (not of another
  database or a table function), but no table lists it in `dependencies_*`, so no
  insert fires it. This was seen on an upgrade path where an MV was dropped without
  `SYNC` and created again ([MIGRATION_PLAYBOOK.md](../guides/MIGRATION_PLAYBOOK.md));
  the scratch install of refresh is that upgrade path: the base, then the new
  migrations.

**Probes,** dictionaries and refreshes first: they see the database as installed, not
the rows of the data-flow probe.

- **dictionaries** with a `CLICKHOUSE` source of this server (no `HOST`) are loaded
  (`SYSTEM RELOAD DICTIONARY`); one that does not load fails with the server's error;
- **refreshable views:** the first refresh must succeed, watched in
  `system.view_refreshes`. One created with `EMPTY`, as the statement that defined it
  says, is refreshed first with `SYSTEM REFRESH VIEW`. A failed attempt fails refresh
  even when a retry of the server would succeed. A refresh still running after one
  minute (a source that does not answer from the test server) is a warning naming the
  view, which stays unproven, and refresh goes on;
- **the data-flow probe:** one row of defaults is inserted into every table of a local
  storage engine: MergeTree family, Log family, Memory, Null, Set, Join, Distributed,
  KeeperMap, EmbeddedRocksDB. Not into a Buffer, whose flush runs in the server's
  context, nor into streaming or external engines. The materialized views that fired
  (`system.query_views_log`, attributed through `initial_query_id`) must equal those
  the graph expects, transitively through MV targets and `Distributed` destinations;
  the views behind a `Buffer` fire at its flush and are not expected. Every probe runs
  on one server, whose logs are flushed with a local
  `SYSTEM FLUSH LOGS query_log, query_views_log`: only the logs it reads, and not
  `ON CLUSTER`, which would be a distributed DDL task queued with all others. On one
  shard, `Distributed` writes to the local replica.

**Cycles order cannot fix** (R2): an MV firing on an RMV without `TO` that is not created
`EMPTY`, and an MV firing on a self-filling engine (`MaterializedPostgreSQL`), fail with
advice. An MV firing on an engine not known to be passive, or on an MV without `TO`, is a
warning.

The probes need `SYSTEM FLUSH LOGS` and the system logs `query_log` and
`query_views_log` (on by default). The class and references of every object are written
to `schema.lock` ([MODULE_FORMAT.md](MODULE_FORMAT.md)).

## Files from the history

**No reverse substitution**
([DESIGN.md, "Schema refresh"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#schema-refresh)).
The installs run with the real values of the variables: dictionaries load with their
credentials, refreshable views refresh. The history comes from the original SQL of
successfully executed serial install plans (base, then HEAD). Recorded migrations
and skipped files are not included.

**An unchanged object.** An object that a schema file of the base created and that no
statement after it touched (no `CREATE` again, `ALTER`, `RENAME`, `EXCHANGE`), whose
canonical DDL after the scratch install equals its `schema.lock` entry, the placeholders
of the entry expanded with the values of the refresh and formatted by this server, did
not change only if the lock's visible placeholder bindings also match the history.
A file of an untouched base definition with manually changed bindings is refused
even when their expanded values agree, whether its lock is retained or regenerated. Otherwise **its file (placeholders, comments, formatting) and its lock
entry are kept verbatim**. Text output: "N unchanged kept verbatim"; JSON `verbatim`. An object a
migration touched is written from its history even when its DDL equals the lock: equal
values of the test server hide `${M}` or `300` written where `${N}` was, the server hides
a password, and the lock does not keep the arguments of the calls of parameterised views
(below).

**Any other object** — new, changed by a migration, edited by hand, without a lock yet —
is written from **the statement that defined it last** in the scripts the install ran.
This is a lexical pass over `CREATE`, `DROP` of one name or several, `RENAME`,
`EXCHANGE`, `ALTER` and `DETACH`:

- a `CREATE … IF NOT EXISTS` of an existing object, and an `ALTER` that is a mutation
  or a partition operation, change nothing;
- `REPLACE TABLE` and an `ATTACH` with a definition give an object whose definition is
  taken from the server, never from a definition before them; an `ATTACH` of a name
  alone after its `DETACH` brings the object back as it was;
- the file of an object a migration dropped is removed;
- an object a migration renamed moves to a file of its new name, in the folder of its
  old file.

The file is then written in one of two ways.

**A full `CREATE` changed by nothing but its name:** the file is that statement — a
schema file of the base byte for byte, or a migration statement with the final name
(unqualified), `IF NOT EXISTS` where rule `idempotent_ddl` needs it and `ON CLUSTER`
where the topology wants it (not for an object allowed `on_cluster`). Its placeholders,
comments and statement-level `SETTINGS` stay.

Its lock entry is the canonical DDL of the server with the placeholders of the
statement [at their places](#placeholders-by-place).

**The lock keeps no argument of a parameterised view.** Every lock entry writes the
argument of a call of a parameterised view of the database `'[HIDDEN]'`, on every
release: `SELECT k FROM pv(n = '[HIDDEN]')`. 26.11 and later show no other text, and an
entry must be the same whatever release wrote it; the value lives in the schema file.
So an argument changed by hand or by a migration changes no lock entry (the file
changes, from the migration). A call of a view of another database keeps its arguments.

**Comparison leaves out what the server hides; generation does not.** Objects are
compared by their canonical DDL and the facts the server gives. A value the server
hides is left out of the comparison: a password, and the arguments of the calls of
parameterised views, which 26.11+ hides and canonical DDL hides on every release
([TESTS_FORMAT.md](TESTS_FORMAT.md), "Canonical DDL"). So no comparison sees a changed
argument, on any release: the comparisons with the lock (`install` over existing
objects, `adopt`), the proof of `schema refresh`, `check consistency` and `diff`.
Refresh additionally compares the original BASE and HEAD statements for an untouched
object whose canonical DDL contains a hidden value, including installed dependency
modules. The identity of placeholder bindings is checked in those dependency files too.
A non-cosmetic edit of an object with hidden values is refused because equivalence cannot be proven from
the catalog; change it with a migration instead. Generation keeps what is known: a
file is written from the statement that defined the object, with its values and
placeholders, never with `'[HIDDEN]'`; an object whose file would come from the server
with a hidden argument fails the refresh (below).

**`ALTER`ed after its definition, `CREATE … AS other`, `CREATE TABLE … AS SELECT`, or
without a definition in the history:** the object is dumped (where the server hides an
argument of a parameterised view it calls, 26.11+, the refresh fails, exit 2,
`refresh_refused`, at the statement that changed it last (with no place when no
statement defined it): the file would pass `'[HIDDEN]'`, which a `String` parameter
takes as a value; define the object with a full `CREATE` in a migration instead of `ALTER …
MODIFY QUERY`), with the built-in
transforms of [`schema dump`](CLI.md#schema-dump). The Keeper arguments of a replicated
engine are kept as the definition wrote them (transform 7). What the server does not
keep comes from the definition: `EMPTY` of a materialized view, and the settings of a
query in the `SETTINGS` of a `CREATE TABLE`, such as
`allow_suspicious_low_cardinality_types`, without which the table cannot be created
again.

The placeholders of its history are written back [at their places](#placeholders-by-place),
in the file and in the lock entry. A CREATE-only setting absent from server DDL is
an exception for the lock, not for the file: on MergeTree tables,
`allow_suspicious_low_cardinality_types` and `max_threads` written by the defining CREATE
are preserved in the file and omitted from the lock only if the server omits them.
Other missing parameterized places still cause a refusal.

### Placeholders by place

**In short:** the placeholders of the previous `schema/` are carried to the new files by
their place; a new migration may replace one (a full `CREATE`, `MODIFY SETTING`,
`MODIFY TTL`); what refresh cannot carry honestly is refused, and nothing is written.

A placeholder stands only in a place of its object
([MODULE_FORMAT.md, "Where a placeholder may stand"](MODULE_FORMAT.md#where-a-placeholder-may-stand)):
the value of a named setting, the TTL of a table, an argument of the engine that names
a resource of the environment, a key of the `SOURCE` of a dictionary. One elsewhere is
refused before anything is installed ([CLI.md](CLI.md#schema-refresh)).
Both the BASE and HEAD schema files of refreshed modules are checked, including
a HEAD file that would otherwise be retained without regeneration.

The lexical pass keeps, per object and place, the last writer and the
unexpanded parameterized text (if any). Literal writes replace bindings but
retain the writer for diagnostics:

- a full `CREATE` (also `CREATE OR REPLACE`) writes every place of the object;
- `ALTER … MODIFY SETTING` writes the settings it names, `RESET SETTING` removes them;
- `ALTER … MODIFY TTL` writes the TTL, `REMOVE TTL` removes it;
- any other `ALTER` writes none of them (a column, an index, a comment); an engine and
  the `SOURCE` of a dictionary have no `ALTER`;
- `RENAME` and `EXCHANGE` move the places with the object; an `ATTACH` of a name alone
  after a known `DETACH` brings them back;
- a copy snapshots the current parameterized places of its source. `CREATE … AS`
  with an explicit engine does not inherit storage places. A literal overwrite or
  removal clears the current binding, including for subsequent copies. Inherited
  settings and TTL of a `CREATE TABLE … AS` are restored by address; a stale TTL
  also carries its refusal evidence into the copy. A later supported
  `MODIFY SETTING` or `MODIFY TTL` on a copied table records the new binding
  in the same way as on a fully defined table. An unresolved binding in a source
  definition (including a migration-only dependency) is carried into a copy,
  even with an explicit engine, because the columns may still be inherited.

At each place with a placeholder, its text replaces the value the server shows there:
in the file of an object dumped from the server, and in the lock entry. Both retain
that text as written (`INTERVAL ${N} DAY` stays `INTERVAL ${N} DAY`). The lock is
canonicalized after expansion when compared, not while binding. It keeps what canonical
DDL masks as a whole (`'[HIDDEN]'`
of a password, so that comparing needs no secret; the Keeper path `'<path>'`). A value the
server hides in part, a URL with the password of its userinfo hidden, gets its
placeholder: the rest of it is compared. A place with a plain value keeps the value of the
server. No value is compared: the values of the test server may be empty, equal to each
other or to another literal, or normalised by the server (`0.950` shown `0.95`), and a
password the server hides comes back from the statement that wrote it.

**Importing an unknown origin.** A copy of an external or otherwise untracked source,
or an attachment without a known detached definition, is imported from its actual
server DDL. ModHouse does not infer variables from values in metadata it did not
parameterize. Known local bindings are not inherited from a different database with
the same object name. Known author bindings and hidden values remain subject to the
checks below. The normal scratch install and equivalence proofs still apply.

**Refused** (exit 2, `refresh_refused`, naming the object and the file and line of the
statement; what to do: [If schema refresh refuses](../guides/MIGRATION_PLAYBOOK.md#if-schema-refresh-refuses)):

- an unresolved placeholder in the defining statement or in the history of a
  source of a copy, including one in an unsupported place in a migration-only
  dependency; a copy (`CREATE … AS other`, `REPLACE TABLE … AS other`) with
  remaining inherited placeholders outside the supported `CREATE TABLE … AS`
  settings and TTL, also through another copy;
- a placeholder of the file in `schema/` that the file refresh writes does not hold at
  its place, whatever wrote the file (a statement, the server, a copy), when the scratch
  install did not run that file as it is: the base has no `schema.lock` of the module
  (the migrations replay a history from before `schema/`, as after a takeover), or the
  file was edited after the base. The placeholder is the author's. Refresh from the
  commit whose `schema/` holds it (`--base-ref`), or write the object with a full
  `CREATE` with the placeholder in a migration. A file the install ran is accounted for
  by the history: a migration after it may replace the placeholder;
- a place the history writes a placeholder to that the DDL of the server does not show,
  e.g. another number of engine arguments;
- a `RENAME COLUMN` of a column the TTL with a placeholder names, unless a `MODIFY TTL`
  after it writes the TTL again: the server rewrites the TTL, the written text does not
  follow;
- a file of an object dumped from the server that would hold a value the server hides
  (`'[HIDDEN]'`) that no placeholder replaces.

## The order of the lock

**The order of the lock is proven after the dump.** The objects of the refreshed modules
are dropped from the first scratch database in the reverse of the actual executed
fresh-install plan of the second scratch database (including the order of
dependency modules), with `check_referential_table_dependencies = 1`. The server
refuses (code 630) to drop an object a view, an MV or a dictionary still depends on.
Such a refusal is an edge the lock lacks, which `install` could break: refresh fails
naming the object (exit 1, `unexpected`). It is a defect of ModHouse's graph, to be
reported. Only the refreshed modules' objects are dropped; objects of unrefreshed
dependencies remain until the caller drops the scratch database.

This is a serial order proof, not a proof of every parallel schedule. The installer
runs dependency levels in order and can run objects of the same level concurrently.
A missing edge between objects of one level can escape a successful serial install
and reverse drop if their serial order happens to be valid. The server graph checks
and parallel-install integration tests complement this proof.

## The proof

**The proof** runs after every refresh, also when no file changed. The written
`schema/` and `schema.lock` of the modules are installed into a second scratch database,
created like the first, with the same values: fresh, in order C by the new locks,
using the normal installer without the production lock or verification. Then:

- all managed objects in the two installed databases (including dependencies) are
  compared as `check consistency` compares: canonical DDL, objects on one side only,
  the tables a view fires on. The first snapshot uses the graph's
  `system.tables.create_table_query`; the second is read independently with
  `SHOW CREATE`;
- the lock entry of every object not kept verbatim, its placeholders expanded, is
  compared with its object too. Generated definitions with a complete origin also
  pass a lexical check against the current bindings of that origin, with the
  lock's intentional masking applied. This catches equal-valued substitutions
  that the server comparison cannot distinguish.

A difference fails the refresh (exit 2, `refresh_refused`, with the diff
"- history, + written"), and nothing is written.

- A file kept verbatim that differs was edited without a migration, and the error says
  so: change the object with a migration and run `schema refresh`, or revert the edit.
  Refresh does not overwrite it.
- A hand edit of an object that a migration changes too is not seen: the file is
  rewritten from the history.

The proof finds what the lexical pass cannot know, e.g. a column added by `ALTER` under
`data_type_default_nullable` (not Nullable before 26.10) that the `CREATE` of the file
makes Nullable.
