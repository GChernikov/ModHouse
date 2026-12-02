# How schema refresh works

What [`schema refresh`](CLI.md#schema-refresh) does after it has installed the base and
run the new migrations in a scratch database: how it writes each file, and what it
proves before it writes anything. The command itself, its flags and what it needs are
in its card.

## Files from the history

**No reverse substitution** ([DESIGN.md, "Schema refresh"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#schema-refresh)). The installs run with the
real values of the variables (dictionaries load with their credentials, refreshable
views refresh), and the install records every script it runs. For every object the
canonical DDL of the scratch install is compared with its `schema.lock` entry, the
placeholders of the entry expanded with the values of the refresh and formatted by this
server: equal → the object did not change, **its file (placeholders, comments,
formatting) and its lock entry are kept verbatim** (text output: "N unchanged kept
verbatim"; json `verbatim`). Any other object (new, changed by a migration, edited by
hand, no lock yet) is written from **the statement that defined it last** in the
scripts the install ran (a lexical pass: `CREATE`, `DROP` of one name or several,
`RENAME`, `EXCHANGE`, `ALTER`, `DETACH`; a `CREATE … IF NOT EXISTS` of an existing object
and an `ALTER` that is a mutation or a partition operation change nothing; `REPLACE
TABLE` and `ATTACH` give an object whose definition is taken from the server, never from
a definition before them). The file of an object a migration dropped is removed; an
object a migration renamed moves to a file of its new name in the folder of its old
file:

- **a full `CREATE` changed by nothing but its name**: the file is that statement — a
  schema file of the base byte for byte, a migration statement with the final name
  (unqualified), `IF NOT EXISTS` where rule `idempotent_ddl` needs it and `ON CLUSTER`
  where the topology wants it (not for an object allowed `on_cluster`); its placeholders, comments and
  statement-level `SETTINGS` stay. The lock entry is the canonical DDL of the server
  with the placeholders of the statement, by position: the server formats the
  statement with a marker in place of each string literal with a placeholder and each
  setting `name = ${VAR}` (only formatted, nothing installed), and that text is aligned
  with its canonical DDL token by token; every marker gives its place. Values may be
  empty or equal to each other or to another literal. Only a value the server shows
  where the statement does not write it fails the refresh (exit 2, `ProvenanceError`):
  the placeholder could be in either place. A password stays `'[HIDDEN]'` in the lock;
- **`ALTER`ed after its definition, `CREATE … AS other`, `CREATE TABLE … AS SELECT`, or
  without a definition in the history**: dumped (the built-in transforms of [`schema dump`](CLI.md#schema-dump); the Keeper arguments of a replicated engine as the definition wrote
  them, transform 7; what the server does not keep comes from the definition: `EMPTY`
  of a materialized view, and the settings of a query in the `SETTINGS` of a `CREATE
  TABLE`, such as `allow_suspicious_low_cardinality_types`, without which the table
  cannot be created again). The placeholders (other than `database_var`) of its
  definition and of the `ALTER`s after it are put back into the file and the lock
  entry by position, as above: each statement is formatted by the server with its
  markers (an `ALTER` as the server formats an `ALTER`) and aligned with the DDL; a slot
  two statements write gets the placeholder, or the plain value, of the later one. The
  semantics of `ALTER` are not recomputed: a slot is where the server shows its value,
  at the place the statement writes it (the commands of an `ALTER`, without its header
  and the parentheses the server prints around each). Placed is a placeholder in a
  string literal or as the value of a setting (`name = ${N}`), in any command; one in a
  `CREATE … AS`, `REPLACE TABLE` or `ATTACH`, one the server shows as code
  (`INTERVAL ${N} DAY`, `Decimal(${P}, 2)`, an identifier), or a value the server shows
  where no statement writes it fails the refresh (exit 2, `ProvenanceError` with the
  object and the file and line of the statement): "redefine the object with a full
  CREATE in a migration". Rule `alter_of_templated_object` of `lint --base-ref` finds the
  first two kinds before.

## The proof

**The proof**, after every refresh, also when no file changed: the written `schema/` and
`schema.lock` of the modules are installed into a second scratch database with the same
values (fresh, in order C by the references of the files), and every object of the
refreshed modules there is compared with the first install as `check consistency`
compares (canonical DDL, objects on one side only, the tables a view fires on); the
lock entry of every object not kept verbatim, its placeholders expanded, is compared
with its object too. A difference fails the refresh (exit 2, `ProofError` with the
diff, "- history, + written") and nothing is written. A file kept verbatim that
differs was edited without a migration, and the error says so: change the object with
a migration and run `schema refresh`, or revert the edit (refresh does not overwrite
it). A hand edit of an object that a migration changes too is not seen: the file is
rewritten from the history. The proof
finds what the lexical pass cannot know, e.g. a column added by `ALTER` under
`data_type_default_nullable` (not Nullable before 26.10) that the `CREATE` of the file
makes Nullable. The second scratch database is created like the first.

## The object graph

**The object graph is proven before the dump** ([DESIGN.md, "Order"](https://github.com/gchernikov/modhouse/blob/main/docs/DESIGN.md#order)); every problem is
listed and refresh fails (exit 2) before writing anything:

- **an object the database does not list:** a schema file whose `CREATE` ran and left
  nothing in `system.tables` (a function, a global object) — ModHouse manages the
  objects of the database;
- **a schema file with no object behind it:** neither the schema of `REF` nor a migration
  creates it (a new object of an installed module needs a migration that creates it;
  refresh then writes its file);
- **references the graph cannot see** are refused at their line of the schema file: a
  dictionary or Join table named by an expression (`dictGet(concat('d_', 'a'), …)`,
  `currentDatabase() || '.d'`), a `Merge` engine or `merge()`, `remote()`,
  `remoteSecure()`, `cluster()`, `clusterAllReplicas()`; the fix is a literal name, or
  the object declared opaque (`opaque: true` in `objects` of its module.yaml,
  [MODULE_FORMAT.md](MODULE_FORMAT.md)), which makes it an initiator;
- **the server's own records** must be found by the scan: `loading_dependencies_*`, the
  tables an MV fires on (`dependencies_*`), `target_table` (26.8+), and the tables a
  `DESCRIBE (SELECT …)` of every view and MV logs in `system.query_log` (transitive;
  parameterised views are not probed); a name the scan finds that does not exist (a
  dictionary, a `TO` target) is a problem too;
- **an MV that fires on no table**: it reads objects of the database (not of another
  database or a table function), but no table lists it in `dependencies_*`, so no
  insert fires it — seen on an upgrade path where an MV was dropped without `SYNC` and
  created again ([MIGRATION_PLAYBOOK.md](../guides/MIGRATION_PLAYBOOK.md)); the scratch install of refresh is that upgrade
  path (base, then the new migrations);
- **data-flow probe**: one row of defaults is inserted into every table of a local
  storage engine (MergeTree family, Log family, Memory, Null, Set, Join, Distributed,
  KeeperMap, EmbeddedRocksDB; not into a Buffer, whose flush runs in the server's
  context, nor into streaming or external engines); the materialized views that fired
  (`system.query_views_log`, attributed through `initial_query_id`) must equal those
  the graph expects, transitively through MV targets and `Distributed` destinations
  (the views behind a `Buffer` fire at its flush and are not expected); every probe runs on one server, whose logs are flushed with a local
  `SYSTEM FLUSH LOGS query_log, query_views_log` (only the logs it reads; `ON CLUSTER` would be a distributed DDL task queued with all
  others); on one shard `Distributed` writes to the local replica;
- **dictionaries** with a `CLICKHOUSE` source of this server (no `HOST`) are loaded
  (`SYSTEM RELOAD DICTIONARY`): one that does not load fails with the server's error;
- **refreshable views**: the first refresh must succeed (watched in
  `system.view_refreshes`; one created with `EMPTY`, as the statement that defined it
  says, is refreshed first with `SYSTEM REFRESH VIEW`); a failed attempt fails refresh
  even when a retry of the server would succeed; a refresh still running after one
  minute (a source that does not answer from the test server) is a warning naming the
  view, which stays unproven, and refresh goes on;
- refreshes and dictionaries are probed before the data-flow probe: they see the
  database as installed, not the probe's rows;
- **cycles order cannot fix** (R2): an MV firing on an RMV without `TO` that is not
  created `EMPTY`, an MV firing on a self-filling engine (`MaterializedPostgreSQL`) fail
  with advice; an MV firing on an engine not known to be passive or on an MV without
  `TO` is a warning.

The probes need `SYSTEM FLUSH LOGS` and the system logs `query_log` and
`query_views_log` (on by default). The class and references of every object are written
to `schema.lock` ([MODULE_FORMAT.md](MODULE_FORMAT.md)).

## The order of the lock

**The order of the lock is proven after the dump**: the objects of the refreshed modules
are dropped from the scratch database in the reverse of the order of their new
`schema.lock` (`after`) with `check_referential_table_dependencies = 1`. The server
refuses (code 630) to drop an object a view, an MV or a dictionary still depends on: such
a refusal is an edge the lock lacks, which `install` could break, and refresh fails with
`*ddl.UnprovedOrderError` naming the object (exit 1; a defect of ModHouse's graph, to be
reported). The scratch database is empty afterwards.
