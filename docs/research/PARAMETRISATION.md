# Parametrisation: a guaranteed schema refresh and a portable dump

Research of 2026-12-06. The question: can one mechanism of parametrisation give both a
portable dump of a live ClickHouse database (SQL with placeholders and a list of
variables) and a schema refresh that keeps the placeholders of the author by
construction, not by the coincidence of values? Nothing of the production code, the CLI,
the configuration or the landing page changed; the prototypes and experiments are in
this branch, behind the build tag `research` (§13).

**Answer.** Partly joint, and the joint part is what makes refresh simpler.

- **One shared core: a slot map.** A slot is a place of an object that a statement
  writes as a whole: a setting, a clause of a column, a clause of the object. It is
  found by the structure of the DDL the server formats, never by values. Refresh uses
  it to put the placeholders of the history back; the dump uses it to know where the
  values of an environment are. A prototype of 370 lines of code puts placeholders
  back correctly in all 22 cases it was given, on 25.5, 26.10 and 26.11. These include
  the cases that the alignment of `ddl.Template` gets wrong or refuses.
- **Two algorithms on top of it.** Refresh is exact: the placeholders come from the
  statements of the author. The dump is a policy: which slot becomes a variable is a
  decision by the kind of the slot, made without history. Unifying them further would
  be artificial.
- **Refresh becomes simpler and value-independent.** Today two decisions are taken by
  values, `unchanged` and the alignment of `Template`. On `main` they lose the
  parametrisation silently in 16 of 32 cases measured here (PR #16: 13). In their place
  come a lexical rule of `unchanged` and slot-by-slot placement. The Myers alignment and
  the matching of a marker by its value go.
- **The dump is a separate stage after refresh.** It is worth it as an entry point
  (SPLITTING.md, `portable`) only with safe defaults: endpoints and secrets are
  required variables without defaults, and the proof runs without touching production.

## 1. What exists

### The pipeline of schema refresh (main, `8fb7c27`)

1. A scratch install of the base, then the new migrations, with the real values of the
   variables (dictionaries load, refreshable views refresh), recording every script.
2. `sqlfile.History`: a lexical pass that finds the statement that last defined each
   object (`Origin`: definition, `Altered`, `Changes`, `Renamed`, `Full`).
3. The proof of the object graph.
4. For every object (`engine.dumpTables`):
   - `unchanged`: the canonical DDL of the scratch install equals the `schema.lock`
     entry with its placeholders **expanded with the values of this run** → the file
     and the entry are kept verbatim;
   - otherwise a full `CREATE` changed by nothing but its name (`Origin.Verbatim`) →
     the file is that statement; the lock entry is `ddl.Template`;
   - otherwise (ALTERed, `CREATE … AS`, `ATTACH`) → dumped from the server
     (`ddl.Transform`, `kept`) and the placeholders of the definition and the ALTERs
     put back by `ddl.TemplateAll`.
5. The proof: the written files are installed into a second scratch database **with the
   same values** and compared with the first; the lock entries of changed objects too.

`Template` / `TemplateAll` format each statement with a marker in place of each string
literal with a placeholder and of each `setting = ${VAR}`, then align it with the
target DDL by the longest common subsequence of tokens. A marker matches a token **when
the token shows the value of its placeholder**; a later statement that claims the same
token wins.

### Where a value decides

| # | Where | What decides | What goes wrong |
|---|---|---|---|
| V1 | `unchanged` (`engine/dump.go`) | equality of the DDL at the values of the run | a change of parametrisation that changes no DDL at these values (equal values, a value equal to a literal, an empty value) keeps the old file |
| V2 | `shows` in `Template` | the text of a token equals the value | a value the server normalises (`0.950` → `0.95`) matches nothing: the placeholder is dropped silently |
| V3 | `TemplateAll` skips a statement without a marker | — | a later literal or `DROP` cannot override an earlier placeholder; an unaligned literal equal to a value is refused |
| V4 | the proof | one valuation | V1–V3 are invisible to it |
| V5 | hidden values in a dumped file | — | an object dumped from the server writes `'[HIDDEN]'` into its file; the proof sees `[HIDDEN]` on both sides |
| V6 | `Mark` marks only literals and settings | — | a code placeholder (`INTERVAL ${N} DAY`) of a full `CREATE` is expanded into the lock entry: the lock differs in every other environment |

Not about values, found on the way: `kept` adds back a setting of the definition that a
later `ALTER … RESET SETTING` removed, so refresh refuses a valid migration. History
does not link `CREATE TABLE t2 AS t` to the definition of `t`.

### What was tried before

| Stage | Approach | Why it went |
|---|---|---|
| before H5 | reverse substitution: a value found in a literal becomes `${NAME}` (`ReverseVars`) | equal and empty values, a value inside another literal (GUESSES 8) |
| H5 | a second install with sentinel values `__modhouse_<NAME>_end__` | a dictionary did not load with a sentinel password; a sentinel outside a literal does not parse; the server parses some literals; passwords and numbers were bound back by value |
| H11 | a changed object is its defining statement; lock placeholders searched by value | equal values refused |
| H11a | placeholders by position: markers aligned by LCS (`Template`) | in place; GUESSES 58 lists the reordering risk |
| PR #16 | an object a new migration redefines with a full `CREATE` comes from it, not from `unchanged` | covers the full `CREATE` only (§3) |

## 2. The experiments

All on real servers, reproducible (§13).

### What the server does with a value (`params/server_probe.sql`)

On 25.5, 26.3, 26.10 and 26.11, one throw-away container each (`params/out/*.txt`).
Identical on all four unless the row says otherwise.

| Fact | Consequence |
|---|---|
| A setting is shown as written: `'300'` stays a string, `true` stays `true`; the server's defaults (`index_granularity`) are appended | a setting is a slot by name; its value keeps the kind of literal the author wrote |
| `MODIFY SETTING` of an existing setting changes it in place; a new one is appended; `RESET SETTING` removes it; several in one command too | settings are a map with overwrite semantics |
| The formatter normalises numbers: `0.950` → `0.95` (also `formatQuery`) | matching a value as text fails (V2); formatting the marker through the same formatter does not |
| `INTERVAL 30 DAY` → `toIntervalDay(30)`; `INTERVAL 1 MONTH` → `toIntervalMonth(1)`; `REFRESH EVERY 15 MINUTE` stays | a code position is shown in the formatter's form |
| `MODIFY COLUMN c Type` keeps `DEFAULT`, `COMMENT`, `CODEC`, `TTL`; `MODIFY COLUMN c COMMENT 'x'`, `COMMENT COLUMN`, `MODIFY COLUMN c DEFAULT 'x'`, `REMOVE DEFAULT` each change only their clause; `AFTER` moves the column | every clause of a column is a slot of its own; a command writes the clauses it lists |
| `ADD COLUMN IF NOT EXISTS` of an existing column and `MODIFY COLUMN IF EXISTS` of a missing one change nothing | a no-op decided by structure (does the column exist), not by values |
| `MODIFY TTL` replaces the TTL, `REMOVE TTL` removes it, `MODIFY COMMENT` replaces the comment, `MODIFY REFRESH` the schedule | overwrite semantics per clause |
| Hidden: `PASSWORD` of a dictionary source, `kafka_sasl_password`, the secret key of `S3`, the password of `MySQL` / `PostgreSQL`, the password in a `URL` (26.3+; **25.5 shows it**), the argument of a parameterised view (26.11+). `format_display_secrets_in_show_and_select = 1` does not show them without the server setting and the grant | a dump cannot read secrets and must not rely on the server to hide them |
| `formatQuery` does not hide: a marker in a password position survives formatting | slot placement can carry the placeholder of a secret |
| `ALTER … MODIFY SETTING` is not supported by `Kafka` (code 48) | a Kafka table changes by a full `CREATE` (it holds no data) |
| `ENGINE = Kafka(named_collection)` shows only the name; a named collection used by a table cannot be dropped | a named collection is a parameter by name and an external dependency |
| 25.5 and 26.3 refuse `CODEC` before `COMMENT`; 26.10 accepts it and prints `COMMENT` first | a slot is found in the formatted DDL, never in the author's order |
| `EXCHANGE` moves definitions with names; `CREATE TABLE c AS r` copies the definition with its settings; `DETACH` / `ATTACH` keeps it | moves and copies need history rules |

### Refresh with values that hide the change (`TestResearchParams`)

32 cases. Each is a base (schema files and their lock), one migration, and a refresh
with values that make the change invisible (`A = B = 'x'`, `N = M = 300`, `P = ''`,
`R = '0.950'`). The outcome is:

- `silent`: refresh succeeds, but the upgrade and a fresh install of the written files,
  both with other values, differ;
- `refused`: a loud error;
- `lock`: the files are right, but `CheckSchemaLock` fails with other values;
- `file`: a wrong file the comparison cannot see;
- `ok`.

The cases were run on main, on PR #16, and on a 22-line incremental prototype on top of
PR #16 (`params/incremental.patch`). The prototype adds a lexical `unchanged`, aligns
every ALTER, restores the origin on `DETACH` / `ATTACH`, and fixes `kept` for
`RESET SETTING`. Single topology, 26.10 (`params/out/refresh-matrix-26.10.txt`).
Identical results on 25.5 and 26.11.

| Group | main | PR #16 | incremental |
|---|---|---|---|
| full `CREATE` redefines (3) | 3 silent | ok | ok |
| `ALTER` changes a templated slot (column, setting, comment, composite, two placeholders, drop + add, three ALTERs, `MODIFY QUERY`; 10) | 10 silent | 10 silent | ok |
| `ALTER` of a neighbour to the value of a placeholder; `RESET SETTING` with and without a placeholder (3) | 3 refused | 3 refused | ok |
| `EXCHANGE` of two templated tables | silent | silent | ok |
| `CREATE TABLE t2 AS t`, `t` templated | silent | silent | silent |
| `ADD COLUMN IF NOT EXISTS` of an existing column | ok | ok | **silent** (regression) |
| a value the server normalises, object touched by `ALTER` | silent | silent | silent |
| a value the server normalises, or `INTERVAL ${N}`, in a full `CREATE` (2) | lock | lock | lock |
| `MODIFY TTL … INTERVAL ${N} DAY` | refused | refused | refused |
| a Kafka table with `kafka_sasl_password = '${PW}'`, then `MODIFY COMMENT` | file: `'[HIDDEN]'` | same | same |
| new column with a placeholder, rename of a table or a column, `DETACH` / `ATTACH`, a value also a literal elsewhere, a value with a quote, a setting written `'${N}'`, a control (8) | ok | ok | ok |
| **total ok / silent** | **9 / 16** | **12 / 13** | **25 / 3** |

The Kafka case deserves a note. Refresh writes `kafka_sasl_password = '[HIDDEN]'` into
the schema file and succeeds: the proof compares `[HIDDEN]` with `[HIDDEN]`. A fresh
install would create the table with the password `[HIDDEN]`. Only rule `hidden_secret`
of `lint` finds it, after refresh wrote it.

### The slot prototype (`TestResearchSlots`)

`internal/ddl/research_slots.go` finds the slots in the DDL as `formatQuerySingleLine`
prints it, follows the writes of every `ALTER` command, and puts the text of the last
writer of each templated slot into the server's DDL. The text is formatted by the server
with markers: `'modhouse_slot_<n>'` for a literal, a number for a placeholder that is a
token of its own. The test runs each history twice, with the run values and with other
values. The result, expanded with each, must equal the canonical DDL of that run (`Same`).

22 of 22 pass on 25.5, 26.10 and 26.11. They include the `ALTER` cases of the table above
and those the incremental route leaves:

- `0.950` normalised;
- `INTERVAL ${N}` in a full `CREATE` (the entry is `toIntervalDay(${N})`: portable) and
  in `MODIFY TTL`;
- `ADD COLUMN IF NOT EXISTS`;
- the hidden Kafka password, kept as `'${PW}'`;
- a placeholder in the query of an MV.

`EXCHANGE`, `RENAME`, `DETACH` / `ATTACH` and `CREATE … AS` are history rules (§7), not
slots, and are not in this test.

## 3. Positions: the slots

A slot is identified by a path in the DDL as the server formats it. The same path is
found in the formatted statement of the author. There is no alignment and no value.

| Slot (path) | Found by | The server keeps / transforms | Written by | Recovery guaranteed | Contract checked before running |
|---|---|---|---|---|---|
| `setting.<name>` (table, engine, dictionary `SETTINGS`) | `name = value` in `SETTINGS` | as written; numbers formatted; defaults added | `CREATE`, `MODIFY SETTING`, `RESET SETTING` | yes | yes |
| `column.<c>.default` / `.comment` / `.codec` / `.ttl` | the clause in the definition of column `c` | as written; intervals formatted | `CREATE`, `ADD COLUMN`, `MODIFY COLUMN` (only the clauses it lists; `REMOVE …`), `COMMENT COLUMN`, `RENAME COLUMN` (moves), `DROP COLUMN` | yes | yes |
| `comment` | object `COMMENT` | as written | `CREATE`, `MODIFY COMMENT` | yes | yes |
| `ttl` | object `TTL` | formatted (`toIntervalDay(n)`) | `CREATE`, `MODIFY TTL`, `REMOVE TTL` | yes | yes |
| `refresh` | `REFRESH …` of an RMV | as written | `CREATE`, `MODIFY REFRESH` | yes (`MODIFY REFRESH` not in the prototype) | yes |
| `query` | `AS SELECT …` of a view or MV | formatted; own tables qualified (normalised away) | `CREATE`, `MODIFY QUERY` | yes | yes |
| `engine` | `ENGINE = X(args)` | positional args as written; Replicated `{database}` expanded, `currentDatabase()` evaluated (both normalised) | `CREATE` only (no `ALTER` changes an engine) | yes | yes |
| `source`, `lifetime`, `layout` (dictionary) | the clause | as written; secrets hidden | `CREATE` / `CREATE OR REPLACE` only | yes, hidden ones from history only | yes |
| keys, types, names, `TO`, indexes, projections | — | — | — | — | placeholder refused |

**A placeholder may stand:**

- inside a string literal, whole or in part, several in one literal;
- as a token of its own where a number literal is grammatical: a setting value,
  `INTERVAL ${N} DAY`, `ZSTD(${L})`, `LIFETIME(${S})`.

An identifier stays the database variable only (`database_var`).

**SETTINGS need no list** for refresh. Every setting is a slot by name, and the
semantics of `MODIFY SETTING` / `RESET SETTING` are the same for all. A list is needed
only to classify settings for the dump (§8). A setting of the query in a `CREATE TABLE`
(`flatten_nested`, `data_type_default_nullable`) changes structure. The server does not
show it, which tells it apart from a table setting (the oracle `kept` already relies
on). A placeholder there is refused.

## 4. The alternatives

| | Approach | Removes | Adds | Silent cases left (of 32) | Notes |
|---|---|---|---|---|---|
| A0 | main | — | — | 16 | |
| A1 | PR #16 | — | `redefined`, `lockedAtBase` (~50 lines) | 13 | full `CREATE` only |
| A2 | PR #16 + incremental fixes (`params/incremental.patch`) | the skip of statements without markers | lexical `unchanged`, `DETACH`/`ATTACH`, `kept` (~22 lines) | 3 | a regression (`IF NOT EXISTS`); still value matching: normalisation, hidden values, code placeholders; each needs one more patch on the LCS |
| A3 | **slots**: lexical `unchanged`, slot-by-slot placement, history rules | `Template`, `TemplateAll`, `Mark`, `align`, `backtrack`, `Placed`, `Unplaceable` (~330 lines of code) | slot locator, ALTER writes, marking (~370 lines of code in the prototype; ~500 with dictionaries, integration and the rule) | 0 of the slot cases; `CREATE … AS` refused by contract | no value decides; special cases are an explicit table (~12 slot kinds, ~12 ALTER commands) |
| A4 | a second install with other values (differential) | — | a third and fourth install per refresh; generation of alternative values | detects all value-coincidence losses where an alternative value differs | H5 again: validated values (formats, `kafka_num_consumers` ≤ cores, named collections, clusters) fail at `CREATE`; hidden values invisible; external engines see bogus endpoints; doubles the time |
| A5 | placeholders only in objects redefined by full `CREATE`; any `ALTER` of a templated object refused | as A1 | lint | 0, by refusing | forces recreating a MergeTree table to change its TTL or a setting: against the requirement |
| A6 | lock without environment values (slots masked), placeholders in files only | `Template` for the lock | masked comparison | as A2 | weakens adopt and `CheckSchemaLock`: a Kafka table pointing at the wrong brokers would pass. Rejected; A3 keeps placeholders in the lock instead |

A4 is useful as a test, not as a mechanism. `TestResearchParams` is such a test (the
upgrade and a fresh install with other values). Keep it in CI for the contract, and
possibly as an opt-in check of a project; never as the guarantee.

**Recommendation: A3.**

- It is the only approach where no value decides anything, and the only one whose
  special cases are written down rather than implicit in an alignment.
- It also gives the portable dump its locator.
- A2 shows how far patches go: 25 of 32, with a regression, and the rest needs more
  patches on the part the research wants to remove.

## 5. The contract

**Supported** (refresh guarantees the placeholders, lint checks before running):

1. Positions: the slots of §3.
2. A placeholder inside a string literal, any number in one literal. Or a placeholder as
   a whole number token. Its value must then be one number literal: install refuses
   another, so a value cannot inject SQL (today `Expand` does not check it).
3. Values: any value, including empty ones, values equal to each other and values equal
   to a literal. Whether the guarantee holds does not depend on them.
4. Operations on a templated object:
   - a full `CREATE` (also `OR REPLACE`), or `DROP` + `CREATE`;
   - the overwrite commands of §3;
   - `RENAME` / `EXCHANGE TABLE` (moves);
   - `DETACH` + a short `ATTACH` of the same name (a pause);
   - commands that write no slot (`ADD INDEX`, mutations, partitions).

**Not supported** (lint error with `--base-ref`, refresh refuses at the statement):

- a placeholder outside a slot: a key, a type, a name, `TO`, an index;
- a placeholder in a setting of the query of a `CREATE TABLE`;
- `CREATE … AS t`, `REPLACE TABLE … AS`, or a full `ATTACH` of a templated object (write
  a full `CREATE`);
- an `ALTER` command that the slot table does not know and that names a column of a
  templated object;
- a placeholder whose value the server evaluates (`currentDatabase()`, a function of it):
  the slot check of §6 refuses it.

Today rule `alter_of_templated_object` refuses code placeholders in an `ALTER`. It
becomes the check of this list, and `INTERVAL ${N}` in `MODIFY TTL` becomes supported.

## 6. The guarantee of schema refresh

These properties are different, and so is who guarantees them:

| Property | Guaranteed by | Scope |
|---|---|---|
| Migrations execute | the scratch install on a real server | with the values of the refresh only; a value that breaks a `CREATE` in production is not seen |
| The resulting schema can be extracted | the server's DDL, as today | every object of the database |
| Placeholders are preserved | **construction**: a slot's text is the text of its last writer, as the server's overwrite semantics give it (§2) | every valuation, for histories in the contract; no value is compared |
| A fresh install equals the upgrade | the proof (two installs) at the values of refresh; for other valuations it follows from the preservation above and from the slots taking their value only where they stand | every valuation, assuming a slot's value does not change structure (§3) |
| External dependencies are available | nothing | refresh needs them only to load dictionaries and refresh RMVs |

What the server hides cannot be verified by any comparison: passwords and other
secrets, and the arguments of parameterised views (26.11+). It comes from the history
only. The same holds for:

- `EMPTY` of an MV;
- the settings of the query of a `CREATE TABLE`;
- the Replicated arguments as written;
- whether a conditional statement was a no-op;
- which statement wrote a slot.

So the history stays necessary: it is the source of the placeholders, never a model of
the result.

**What is verified at run time, and what it is for.** Each templated slot gets one more
check, besides the proof. Its writer's text, expanded with the values of the run and
formatted, must equal what the server shows there. This catches a gap in the slot table
(a command it does not know) whenever the values differ. It is a safety net, not the
guarantee. A gap the values hide is prevented by refusing unknown commands, not by
detecting them.

## 7. The proposed algorithm of schema refresh

1. **The scratch install, History, the graph proof**: unchanged.
2. **History rules** (lexical, value-free):
   - a short `ATTACH` of a name that a `DETACH` removed restores its origin;
   - `CREATE … AS t` with `t` templated is a refusal;
   - the columns of an object are followed through its full `CREATE` and
     `ADD` / `DROP` / `RENAME COLUMN`, which decide `IF [NOT] EXISTS`.
3. **Unchanged, lexically.** In a module with a lock at the base, an object is
   unchanged when its schema file defined it and no later statement touched it
   (`provenance.fromSchemaFile`, which exists). Its file is kept verbatim. Its lock
   entry is kept when the server's DDL still matches it; otherwise it is regenerated
   from the same statement (step 4), with the same placeholders. Without a lock at the
   base (the first refresh after a takeover), today's comparison stays: the files are
   then the author's work, and the old migrations are history.
4. **Changed: slots.** For an object with a placeholder in its history:
   - every statement is marked and formatted by the server (`MarkSlots`, formatting
     only);
   - the writes of each statement are folded (§3), and the text of the last writer of
     each slot is kept;
   - the slots whose last writer has a placeholder are put into the server's canonical
     DDL (the lock entry) and into the dumped file. A full `CREATE` still gives the
     file verbatim; only its lock entry is built this way.
   - A slot shown `[HIDDEN]` keeps `[HIDDEN]` in the lock (as today) and gets the
     placeholder in the file.
   - The check of §6 runs.

   An object without a placeholder in its history is dumped as today.
5. **`kept`**: a setting the history reset is not added back.
6. **The proof**: unchanged.

PR #16's `redefined` is a special case of step 3, so it goes. Its `lockedAtBase` stays,
as the condition of step 3.

## 8. The proposed portable dump and restore

**Who and when.** Moving a schema to another cluster, cloning production into staging,
disaster recovery, going from a single server to a cluster, and adopting ModHouse from
another migrator.

**Algorithm** (`schema dump`, extended; a read-only operation on the source):

1. Read the objects as today (`system.tables`, `SHOW CREATE`), with the built-in
   transforms.
2. Find the slots (§3) and classify each one **by its kind**, never by its value:

   | Class | Slots | Written as |
   |---|---|---|
   | secret | `[HIDDEN]` shown by the server, and the secret slots of a list ModHouse keeps (25.5 shows the password of a `URL`): `PASSWORD`, `*_sasl_password`, `S3` secret key, the password of `MySQL` / `PostgreSQL` / `MongoDB` / `Redis` / `RabbitMQ` / `NATS`, `HEADERS` of an HTTP source | a required variable, no default; the value is never read into the output, the manifest, the lock or a log |
   | endpoint | brokers, hosts, ports, URLs, S3 paths, cluster names, `HOST` of a dictionary source, Keeper paths without a macro that makes them unique | a required variable; the source value is offered only on request (`--defaults-from-source`), because staging reading the production topic is an incident |
   | identity of an external system | topics, consumer groups, queue names, users of sources | a required variable |
   | tuning | other settings, TTL, the schedule of an RMV | the literal (no variable) unless the project asks for one, then the source value as default |
   | other | comments, defaults, the literals of queries, an argument of a parameterised view (26.11 hides it) | the literal; a hidden argument is listed for the author, as today |

3. **Variable names** come from the object and the slot path, never from the value:
   `EVENTS_QUEUE__KAFKA_BROKER_LIST`, `D_COUNTRIES__SOURCE_PASSWORD`. A positional
   argument without a known name is `…__ENGINE_ARG2`, listed for review. Two slots
   share a variable only by an explicit rule of the project (`slot kind → name`), never
   because their values are equal. The names are stable from one dump to the next.
4. **The manifest**: every variable with its object, slot, class, default, and whether
   it is required or secret. It also lists the **external dependencies** the slots name:
   - named collections, clusters and macros;
   - storage policies;
   - the sources of dictionaries, brokers and buckets;
   - other databases;
   - functions (global objects).
5. **The proof, without production.** The dump is installed into a scratch database on
   the test server of the project. It uses safe values: unroutable endpoints, a scratch
   Keeper prefix, dummy secrets, and no dictionary loading. It is compared with the
   source by canonical DDL **with the slots masked** (the structure), plus a report of
   each slot's value (source vs default). Nothing reads from production but its DDL.
   No broker is consumed and no production Keeper path is used.

**Restore** is `modhouse install` of the dumped module with a file of values. That
gives:

- the order C, with streams created last (DESIGN.md, "Order");
- the state tables;
- `ON CLUSTER` by the topology of the target.

There is no new executor. Out of scope: data, RBAC, named collections themselves, and
infrastructure.

**Adoption** (another migrator → ModHouse) is the same dump: the files arrive with their
placeholders written, instead of the literals the author replaces by hand today.

## 9. Changes to the code base

| | Approach A3 (refresh) | Portable dump (later stage) |
|---|---|---|
| Removed | `ddl.Template`, `TemplateAll`, `Mark`, `place`, `claims`, `shows`, `align`, `backtrack`, `markedLiteral`, `TemplateError` (`template.go`, 277 lines of code; `TestTemplate`, `TestAlign`); `Origin.Placed`, `Templated`, `Unplaceable` (51); the value comparison of `unchanged` for locked modules; PR #16's `redefined` | — |
| Simplified | `provenance.fromHistory` / `placeFile` / `serverFile` (one path for full and altered objects); rule `alter_of_templated_object` | `schema dump` gets classes instead of the author's manual edits |
| Kept | History, the proofs, `Normalise`, `Transform`, `kept` (fixed), canonical comparison and `Same` | the dump, its transforms, `install` |
| New | the slot locator (formatted CREATE: columns, clauses, settings, dictionary clauses), the writes of ~12 `ALTER` commands, `MarkSlots`, the slot check, three history rules, the value check of a bare placeholder | slot classes, the list of secret slots, names, the manifest, the masked comparison, the safe values |
| Production code (lines of code, without comments) | ≈ +500 / −400 | ≈ +500 |
| Special cases | explicit: ~12 slot kinds, ~12 commands (instead of an alignment whose cases are implicit) | the classes of engine arguments (a table per engine, unknown → review) |
| A new release of ClickHouse | a new clause: no slot, so a placeholder in it is refused (safe by default); a new `ALTER` command: refused on templated objects until added | a new engine: its arguments go to review |
| Limits for users | §5: `CREATE … AS` of a templated object, placeholders in keys and types, unknown `ALTER` commands on templated objects | secrets and endpoints must be provided |

## 10. The fate of PR #16

- **Its bootstrap part** (a stale `schema.lock`: migrations it does not include are run,
  not recorded) is independent of this research and correct. Ship it as its own PR
  (DR1 of the roadmap).
- **Its refresh part** (`redefined`) is superseded by step 3 of §7: lexical `unchanged`
  covers every object a migration touches, not only one redefined by a full `CREATE`.
  `lockedAtBase` stays. Merging it first does no harm. It fixes the 3 full-`CREATE`
  cases now, and A3 removes it later.
- **Its tests** `TestRefreshParametrisation` and `TestRefreshParametrisationEdges`
  become acceptance tests of A3, together with the 32 cases of `TestResearchParams`,
  turned from outcome reports into assertions.

## 11. A minimal first version

**v1, refresh (one stage):**

1. lexical `unchanged` for modules with a lock at the base;
2. history rules: `DETACH` / `ATTACH`, refusal of `CREATE … AS` of a templated object,
   columns for `IF [NOT] EXISTS`;
3. the slot locator and placement for table slots (settings, column clauses, comment,
   TTL, query, refresh, engine), replacing `Template` / `TemplateAll`; dictionaries keep
   their single full `CREATE` (no `ALTER` exists), so their placement needs only the
   locator of their clauses;
4. `kept` without reset settings; the value check of a bare placeholder;
5. rule `alter_of_templated_object` rewritten as the contract of §5;
6. the 32 cases as assertions on every release of the matrix, single and cluster.

**v2, portable dump**: classes, names, manifest, masked proof, on the same locator. It
waits on a decision of the owner (SPLITTING.md placed `portable` "later, on demand").

**Open questions for the owner:**

- Is a placeholder in the query of a view or MV supported, or refused as "not an
  environment"? The prototype supports it.
- Default for endpoints in the dump: required, or the source value?
- Does the differential check (A4) become an opt-in check of a project
  (`check consistency --values other.env`), or stay a test of ModHouse?
- Does a placeholder in a column `DEFAULT` count as an environment slot? The research
  supports it. The principle "the structure does not depend on the environment" allows
  it: a default is a value, not structure.

## 12. Not covered

- The research harness runs on the single topology only. On a cluster, `ON CLUSTER` and
  the Replicated arguments are handled by the existing transforms, which A3 does not
  change; v1 must run the cases on a cluster.
- Kafka and the other streaming engines were created without a broker. That is enough
  for DDL, but not for a data-flow probe.
- The cost of A3 in production code is an estimate from the prototype, not a measured
  diff.

## 13. Reproduce

```sh
# what the server keeps: one container per release, output in params/out/
docs/research/params/run_probe.sh 25.5 26.3 26.10 26.11

# refresh with values that hide the change (any release, single topology)
make up CH_VERSION=26.10
export MODHOUSE_TEST_DSN=clickhouse://default:modhouse@localhost:19000/modhouse \
  MODHOUSE_TEST_TOPOLOGY=single MODHOUSE_TEST_HTTP_URL=http://localhost:18123
go test -tags integration,research -run TestResearchParams -v ./internal/engine/ | grep RESULT

# the same on PR #16, with or without params/incremental.patch applied
# the slot prototype
go test -tags integration,research -run TestResearchSlots -v ./internal/ddl/
```

Files: `params/server_probe.sql`, `params/run_probe.sh`, `params/out/` (the outputs of
2026-12-06), `params/incremental.patch`,
`internal/engine/research_params_integration_test.go`, `internal/ddl/research_slots.go`,
`internal/ddl/research_slots_integration_test.go`.
