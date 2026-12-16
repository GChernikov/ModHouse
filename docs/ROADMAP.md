# ModHouse — Roadmap

What is built when. Why: [VISION.md](VISION.md). How: [DESIGN.md](DESIGN.md), [spec/](spec/).

---

## Releases

### v0.1 — adopting an existing ClickHouse project

Goal: replace an existing ClickHouse migrator while keeping the project's modules,
deployment entry point, environment-specific options and application tests usable.

- Project model: modules, `depends_on`, prefixes, `schema/` without phases, policies and
  folder groups (tags, rule exemptions, `replicas`),
  implicit single module; `visibility` parsed (rule: M0).
- Topology `single` and `cluster`; state tables (additive evolution); `${VAR}`
  substitution with values from env via `modhouse.yaml`.
- `install`: fresh / managed, `--dry-run`, `--skip-tag`, module list
  (may be built from env: `--module core,reports,$OPTIONAL_MODULES`), linear order
  per module (`--allow-out-of-order` for dev), edited applied migration → error,
  **auto-adopt** (`adopt.auto` + preconditions) for deploys via entrypoint, auto-verify.
- `adopt` with SQL preconditions and comparison with the committed `schema.lock`;
  unmanaged-schema guard.
- **Takeover without a freeze** (added 2026-11-16 for a project whose previous migrator
  keeps getting migrations until every environment has switched): a migration names
  itself in the previous migrator (`-- +modhouse alias <name>`, several for a squash),
  `adopt.previous` lists what that migrator applied; adopt records those, executes the
  rest and compares with `schema.lock` after them; names without a twin or a gap refuse
  before any change; `alias` in `modhouse_versions`; rule `migration_aliases`. Versions
  of up to 14 digits, so ported migrations keep short numbers.
- State: append-only event journal (`modhouse_versions` with `action`), partial-failure
  model (`failed` event, idempotent re-run), migration-only modules execute their
  migrations on fresh install; on a cluster each `ON CLUSTER` statement must finish on
  all hosts before the next one starts (`distributed_ddl_output_mode = 'throw'`, timeout
  = failure; cf. chkit); unknown outcome handled (unfinished `distributed_ddl_queue`
  entries are awaited before applying).
- **Keeper lock** (moved from v0.2): on by default in cluster topology, taken by
  `install` / auto-adopt / `adopt` / `rollback` / `reapply`, `--no-lock`, `unlock` —
  to serialize deployments when multiple application instances run `install` together.
- **Down migrations on allowed environments:** optional `Down` sections, `rollback`,
  `reapply`, gated by `allow_rollback` (the consuming project sets it per environment) —
  for stands (VISION: no Down migrations in production; a failed deploy goes forward,
  M2).
- `verify`: missing objects, replica placement (all replicas / exactly one for RMV).
- `validate`: rules `module_graph`, `schema_lock`, `migration_names`, `unique_versions`,
  `migration_aliases`,
  `migration_order` (`--base-ref`), `file_object_name`, `module_prefix`, `on_cluster`,
  `idempotent_ddl`, `variables`, `unique_object_names`; deterministic, all violations.
- `test`: smoke, contracts, scenarios, layer dependencies; works on a schema created by
  any migrator (no ModHouse state read); scenarios and scratch databases only where
  `test_environment: true`, `--no-scenarios` for read-only checks anywhere.
- `check consistency --base-ref`; **`schema refresh`** (engineer writes only the
  migration, one command regenerates `schema/` and `schema.lock`; consistency in CI catches a forgotten
  refresh).
- `dump`, `diff` (used to align `modules/` with production), `status`, `plan`,
  `new migration`, `migration rebase`.
- **Migration parity:** preserve the deployment, rollback and schema checks covered by
  the existing workflow being migrated.
- Output formats: text, json.
- Static binary (no CGO) to put into an application image.
- **No waiting for the server inside `install`** (decided 2026-11-23; `connection.attempts`
  and `--wait`, planned on 2026-11-16, were never built and are dropped): an unavailable
  server is an error at once. Waiting is a step of the pipeline, which decides how long
  and what to do then (a healthcheck, `docker compose up --wait`, a restart policy).
- No public Go API: every package is under `internal/` (decided 2026-11-14, DESIGN.md
  "Public API"); a project extends ModHouse by configuration (policies, groups, naming,
  `x-*` keys ignored).
- Examples: `shop`.
- Docs: README quick start, spec/, guides CONFIGURATION, MIGRATING (generic + from
  another migrator), FROM_GOOSE, POLICY, MIGRATION_PLAYBOOK, TESTING.

### v0.1 hardening — the server is the oracle (before the v0.1.0 release)

Why: adoption rehearsal (stage 9) and the review that followed showed that ModHouse's main
fragility is knowledge about the server and the data model hard-coded in the code:
alphabetical order inside a phase, a hash of `SHOW CREATE` text (its format depends on
the version and on server settings), regexes over `EXPLAIN QUERY TREE` text, closed
lists of object kinds and "external" engines, regex stripping of database prefixes,
reverse substitution of env values in `schema refresh`. Research:
[TOOLS_SURVEY.md](research/TOOLS_SURVEY.md) (how other tools solve it),
[SERVER_FACTS.md](research/SERVER_FACTS.md) (what ClickHouse exposes and what its source says, by topic).

**Principle** ([DESIGN.md](DESIGN.md#principle)): every fact about the server or the data
model is asked from the server; if it cannot tell, a default in config; if even that is
impossible, a guess covered by a test in the version matrix. An unsupported environment
fails before anything is applied. The guesses of today's code, each with its target class
and stage: [GUESSES.md](research/GUESSES.md).

**Decisions** (2026-11-04/05, with the user; details in [DESIGN.md](DESIGN.md#the-server-is-the-oracle)):

- **Support:** self-hosted first, Cloud fails fast; current and previous LTS + latest
  stable + the compatibility baseline on every PR, the other supported
  stable, the previous LTS and `head` nightly; older servers refused, untested releases
  warned ([Support](DESIGN.md#support); matrix of 2026-11-06: 25.5, 26.3, 26.8, 26.10 /
  nightly 25.8, 26.9, head).
- **No phases:** flat or freely nested `schema/`, folders never define order; tags on
  folders through `groups` ([Layout](DESIGN.md#layout-without-phases)).
- **One classification:** kind from the server (`table`, `view`, `mv`, `rmv`, `dict`,
  `function`, `other`) + engine; policies are selectors; tags propagate along references
  ([Kinds, placement and tags](DESIGN.md#kinds-placement-and-tags)).
- **Order fixed once in `schema.lock`**, derived by `schema refresh`; no manual
  `depends_on` between objects ([Order](DESIGN.md#order)).
- **Order protects data:** passive is known, everything else is an initiator; order C —
  modules one by one (passive, then triggers), then one tail of initiators for the
  whole run; R2 checks cycles only; `plan --explain`
  ([Order](DESIGN.md#order)).
- **Canonical DDL** (`formatQuerySingleLine`, pinned settings) stored in the lock and
  shown as a diff; no scratch databases on production ([Comparison](DESIGN.md#comparison)).
- **Refresh without reverse substitution:** unchanged files verbatim, a changed object
  is the statement that defined it, proven by an install of the written files
  ([Schema refresh](DESIGN.md#schema-refresh)).
- **Unknown `CREATE` kinds** are opaque initiators, not rejections
  ([Unknown object kinds](DESIGN.md#unknown-object-kinds)).
- **One database per project** in v0.1 ([DESIGN.md](DESIGN.md#one-database-per-project)).
- **Replicated engines without Keeper arguments** (2026-11-11) are the recommended form,
  the server fills in `default_replica_path` / `default_replica_name`: refresh keeps the
  form of the defining statement after an `ALTER`, `dump.replicated_args: omit` leaves
  out the defaults in a dump of a live database, preflight checks that the settings are
  equal on every replica ([MIGRATION_PLAYBOOK.md](guides/MIGRATION_PLAYBOOK.md#replicated-tables)).
- **Naming and files:** one object per file, identity = namespace + name, lock with kind /
  file / `after` / DDL, collisions and non-portable names refused, naming rules in config
  ([Naming and files](DESIGN.md#naming-and-files)).

The server facts these decisions rest on are summarised in
[DESIGN.md](DESIGN.md#facts-the-design-rests-on) and detailed in
[SERVER_FACTS.md](research/SERVER_FACTS.md).

### v0.1 CI groups (first of the remaining stages)

- **C0. Groups of the CI** (decided 2026-11-23). One run of the whole matrix is 16
  environments, 74 minutes of work and 19 of real time (one measured run, under parallel
  load). Every version crossed with every topology is not needed on every commit: a
  defect usually shows on the oldest or the newest release.

  | Group | When | What |
  |---|---|---|
  | `commit` | before a commit, on a pull request | lint, unit, 25.5 `odd` cluster, 25.5 single, 26.10 cluster, 26.10 `eager` single, the corpus on 26.10 on both topologies, examples, cross-version (4 min 40 s) |
  | `full` | at the end of a stage, before a release, nightly | every environment (8 min 45 s) |

  - **The price:** a defect only on 26.3 or 26.8 is found at the end of the stage, not at
    the commit. The boundary releases, unusual server settings and shards are checked
    every time.
  - **`-race` in one environment of a group,** not in all: races are in the Go code and do
    not depend on the release of ClickHouse. The gain is measured in this stage.
  - **A change of documentation only** needs `go test .` (the diagram of the layers).
  - **Not taken:** choosing tests by changed files (nearly everything depends on `engine`:
    little gain, and a defect can be missed); merging `odd` with plain 25.5 in `full`
    (unusual settings can hide a failure under the defaults); dropping a supported
    release (a decision about the product, not the CI).
  - The commit rule of CLAUDE.md and CONTRIBUTING changes with this stage: `commit` before
    a commit, `full` at the end of a stage and before a release.
  - Accepted when `go run ./internal/ci` runs each group by name, the workflows read the
    same groups, the times of the three groups are measured and written here, and a full
    run is green.
  - **Done 2026-11-24.** The times above are one run each with 4 jobs, lint and unit
    included. `-race` on the integration suite of 26.10 cluster: 61 s against 51 s (one
    run each). The corpus of `commit` takes both topologies, because on 26.10 cluster
    only one of its nine schemas runs. Six run on 26.10; `umami`, `uptrace` and
    `uptrace_clustered` stop at 26.8 and are checked by `full`. The nightly workflow runs
    `full` with the nightly releases and the corpus on every release. The group `quick`
    (lint, unit, 26.10 single and cluster: 2 min 43 s) was removed the same day: one
    minute faster than `commit`, it was not worth a command; while debugging a group is
    narrowed (`CI_VERSIONS`, `CI_TOPOLOGIES`, …).
  - **Times after the cluster of two shards** (M0, 2026-11-24; first measured 3 min 46 s
    and 8 min): `commit` 4 min 40 s, `full` 8 min 45 s, one run each with 4 jobs. The
    longest environment sets the time: 25.5 `odd` cluster (4 min); 26.10 cluster on two
    shards takes 3 min 45 s against 2.5–3 min on one, its corpus 2.5 min against 2.
    Runs vary by about a minute with the load of the machine.

### v0.1 rules — what a rule is (before the v0.1.0 release)

Why (review of 2026-11-23, every finding reproduced on a throw-away project): "rule" covered
three different things. Turning off a check ModHouse relies on gave a wrong result with exit 0
(a badly named migration never applied, `rollback` of a shared version in one module of
two, a module silently taking the table of another, a cycle of modules installed), and a
rule of style stopped a deploy (`install` refused a missing `COMMENT`). M0 comes before M1,
which makes the levels and codes of the rules a public contract.

- **M0. Project errors and one scheme for all rules** (decided 2026-11-23):
  - **First: a mistyped section marker never runs Down as Up** (decided 2026-11-23,
    reproduced on 26.8). After `-- +goose Dwon` the statements below stay in the Up
    section: a `DROP TABLE` written for a rollback passed `validate`, ran in `install`,
    and the run exited 0. The same happens with `-- +Goose Down`, `-- + goose Down`,
    `-- goose Down`, `# +goose Down`, `/* +goose Down */` and `-- +modhouse down`.
    - **A malformed marker is a project error**, reported before any change with the
      right spelling: an unknown word after `+modhouse` / `+goose`, another case of the
      tool's name, a space after `+`, another kind of comment, a comment of exactly the two
      words `goose down`. Ordinary text that merely contains these words is left alone.
    - **`-- +modhouse up` / `down` become the format of the project**, in one family with
      `alias`, `breaking` and `allow`. A migration stays one file (no `.up.sql` /
      `.down.sql` pairs: checksum, the content in the journal, `rebase` and review work on
      one unit, and Down is optional). `up` stays optional: a file without markers is all
      Up. `-- +modhouse statement begin` / `end` keep a block as one statement, for the
      rare inline data with an unquoted `;` (not `begin`: ClickHouse has no transactions).
    - **`+goose` is still read**, with no change of files: rewriting a header changes the
      checksum, and an applied migration would count as edited. The two families are not
      mixed in one file. The examples and the docs use `+modhouse`;
      `+goose` stays in the guide FROM_GOOSE.
    - Docs: MODULE_FORMAT, DESIGN, FROM_GOOSE, the playbook. Accepted when every spelling
      above stops `lint`, `plan` and `install` before any statement, and goose files
      already applied are not reported as edited.
    - **Done 2026-11-24:** rule `section_markers`, the first project error (always run, a
      config error under `rules:`); `-- +goose NO TRANSACTION` is read too. The two
      migrations of `examples/shop` keep `+goose`: they are applied at the base ref, so
      rewriting their markers is an edit for `check consistency`. They move to
      `+modhouse` with the cosmetic edits below, which prove that change cosmetic.
  - **Then: repeatable migrations are removed completely** (decided 2026-11-23; what they
    were, why they went and what a return must solve:
    [research/REPEATABLES.md](research/REPEATABLES.md)). They duplicated `schema/` as a
    source of truth: a row added to a repeatable `INSERT` doubled the existing rows with
    exit 0, one could silently replace a view of `schema/`, and no example uses them. The
    point is less code and fewer states, so nothing stays behind a flag or as a shim.
    - **Out of the code:** `migrations/repeatable/` in the loader and `Module.Repeatables`;
      their branches in plan, apply, status, rollback, preflight, adopt, the scratch
      install and the rules; repeatables in the tail (`writes`); `state.Repeatables`,
      `RecordRepeatable`, `Tables.Repeatables`, the table `modhouse_repeatables` and its
      grants; `--apply-repeatables`, `adopt.apply_repeatables`, `tables.repeatable_table`
      (refused afterwards as any unknown key); their fields in text and JSON output;
      their tests and testdata.
    - **Nothing is left** (decided 2026-11-24, replacing a project error for a leftover
      `migrations/repeatable/`): such a directory is ignored like any other, and a table
      `modhouse_repeatables` is not known to ModHouse.
    - **Replacement:** a view or dictionary is its file in `schema/` plus a migration with
      `CREATE OR REPLACE`; small reference data is a view over `VALUES` in `schema/`,
      run through the whole cycle in this stage.
    - Docs: spec CLI, CONFIG, MODULE_FORMAT, STATE_TABLES; DESIGN, VISION; guides POLICY,
      MIGRATION_PLAYBOOK, MIGRATING, FROM_GOOSE. Accepted when no code path, flag, setting
      or state table of repeatables remains, the lines removed are counted in the commit,
      and ci-local is green.
    - **Done 2026-11-24:** production code 434 lines out, 128 in; the project error
      `repeatable_dir` added with them was removed the same day; `examples/shop` gets `v_order_statuses`, a view over
      `VALUES` with a migration and a contract, through `check` on every pull request.
      The key is `state.repeatable_table` (not `tables.`), refused now as unknown.
  - **Then: a DSN over HTTP is refused** (decided 2026-11-23, reproduced on 2 shards × 2
    replicas of 26.8, the driver alone on 25.5 and 26.10). With `http://` a migration that
    failed on one host of four ended with exit 0 and `executed` in the journal: the driver
    sees no error of `ON CLUSTER`, on a failure or on a timeout. After a cancel the query
    goes on running on the server, so a run stopped by `SIGTERM` could release the lock
    during its DDL. Over the native protocol all of this is an error or stops.
    - Everything that changes the database (migrations, state, the lock, `check`) uses
      the native protocol. A DSN whose protocol is HTTP or HTTPS, in any form, is a config
      error before connecting, naming the ports 9000 and 9440.
    - Accepted when `http://` and `https://` DSNs stop every command before any statement.
    - **Done 2026-11-24:** checked when the config is loaded, after `--dsn` and
      `MODHOUSE_DSN`, so `lint` refuses it too; `diff --source/--target` as well.
  - **Then: a cosmetic edit of an applied migration cannot lose data** (decided 2026-11-23,
    reproduced on 26.8). A comment added to an applied migration made `install` refuse and
    advise `reapply`; `reapply` ran `Down` (`DROP COLUMN`), then `Up`: the values of the
    column were gone, exit 0.
    - **A cosmetic edit is not an edit.** When the raw checksum differs, the statements of
      `Up` and `Down` are compared by tokens with `content` of the journal. Equal, and no
      `+modhouse` line changed: `install` goes on and `status` does not report the file.
    - **`reapply` refuses a migration whose statements did not change**, before any
      statement, and the error of an edited migration no longer advises `reapply` for it.
    - Accepted when a change of comments or whitespace passes `install`, keeps the data
      and is refused by `reapply`, and a change of one token is still an edit.
    - **Done 2026-11-24:** `-- +goose` markers rewritten as `-- +modhouse` count as
      cosmetic too, so the two migrations of `examples/shop` moved to `+modhouse` and
      pass `check consistency` from the base ref. Without content in the journal any
      change of the checksum is still an edit.
  - **`install` does not bootstrap over objects that differ from `schema.lock`** (from the
    review of Flyway and Liquibase, decided 2026-11-23, reproduced). A module renamed
    (`reports` → `reports2`) with a new migration in one release counts as new: `install`
    records the migration through `bootstrap` without executing it, the column is missing,
    and `install` and `verify` exit 0.
    - Before any change, every object that already exists in a module to bootstrap is
      compared with its lock entry (canonical DDL, as `adopt` does). A difference stops the
      run with the diff. When the journal holds an installed module that has no files, the
      error names it as a likely rename.
    - A fresh database has nothing to compare. A bootstrap interrupted and re-run from the
      same release passes, because what it created matches the lock.
    - A module removed on purpose stops nothing, also next to a new module in one release.
    - Accepted when the rename above stops before any statement, and a re-run of an
      interrupted bootstrap and the removal of a module still pass.
    - **Done 2026-11-24:** `BootstrapOverError` (exit 2), checked only on a managed
      database and only for the objects that exist.
  - **Next: ModHouse does not get in the way of `Distributed`** (decided 2026-11-23, 18
    valid schemas run through the whole cycle on 26.8, 2 shards × 2 replicas). A
    `Distributed` table is the user's design: ModHouse fixes its own two defects and adds
    no rule about it.
    - **The probes never write outside the scratch database.** Today the data-flow probe
      of `schema refresh` inserts a row through `Distributed(c, 'other_db', t, id)` into
      the real `other_db.t` (`test_environment: true` is the only barrier). Such a table
      is not probed, and that is no error.
    - **Sharding does not fail a valid schema.** The probe reads the log of the server it
      is connected to, so a view on the local table "did not fire" when the row went to
      another shard: with the key `rand()` `schema refresh` failed 8 runs of 12, with
      `id + 1` always. On several shards no firing is expected behind a `Distributed`:
      the view is proven by the probe's own insert into the local table.
    - **A regression test on two shards**, on a compose of 2 shards × 2 replicas added in
      this stage, with replicated tables (the two "shards" of `modhouse_shards` share one
      `{shard}` macro, so they cannot hold them). The environment `cluster` of 26.10
      moves onto it, replacing the one of 1 × 2: no new environment. The other releases
      stay on 1 × 2.
    - **The playbook** says what to look after by hand: columns of the two tables, and
      `SYSTEM FLUSH DISTRIBUTED` before a migration drops or changes a column (pending
      inserts stay in the queue with `No such column`; they are not lost).
    - **Not taken:** a rule comparing the columns (`ALIAS` only on the `Distributed`, a
      subset of columns, `String` over `LowCardinality(String)`, a wider type are all
      valid and cannot be told from a mistake), a rule against a view on a `Distributed`
      (collecting rows on the initiator can be on purpose), `install` stopped by a
      non-empty queue (normal under live traffic), required names such as `_local`.
  - **Two fixes of the `cluster` mode** (decided 2026-11-23, found on 2 shards × 2 replicas,
    26.8):
    - **RMV placement.** An RMV is created on the connected server, and `verify` expects a
      copy on every shard: on several shards each `install` exits 2, even with nothing to
      do. `replicas: one` becomes one copy in the cluster, as `install` creates it, and
      stays the default of an RMV. A new `replicas: one_per_shard` is for an RMV that
      reads local tables. Which one is the author's design, ModHouse does not guess it;
    - **State writes are synchronous** (`async_insert = 0`). 26.8 has `async_insert = 1`
      by default: with a replica not fetching, `install` waited 120 s on an asynchronous
      insert and failed, though the row appeared later.

    Both are covered by the regression test on two shards.
  - **Done 2026-11-24 (Distributed and the two fixes):** `docker/shards` (ch1–ch4) is the
    cluster of 26.10 (`shardedVersions`); the flow probe takes a `Distributed` table of
    another database as a write outside (not probed) and does not expect the views behind
    a `Distributed` table of several shards on its server (`TestDistributedOnShards`);
    `replicas: one` is one copy in the cluster, `one_per_shard` new; state writes carry
    `async_insert = 0`. The tests that assumed one shard read `chtest.Env.Shards`, and
    `@replicated(NAME)` of the tests puts `{shard}` in the Keeper path.
  - **A project error** is what is certain to fail or to give a wrong result. It has no
    settings: `lint`, `check`, `install`, `plan`, `adopt` and `reapply` stop before any
    change. Naming one under `rules:` is a config error that says why. Only the selected
    modules and their dependencies are checked, so a broken optional module does not
    stop the deploy of another one. "Certain" is strict: what the server can execute is
    a rule.

    | Project error (today's rule) | Without it |
    |---|---|
    | a malformed section marker (new) | the statements of Down run in `install`, exit 0 |
    | an unclosed quote or comment in a SQL file (new) | fails in the middle of a deploy, code 62 |
    | a bad migration name (`migration_names`) | the migration is silently never applied |
    | a version used twice (`unique_versions`) | `rollback` reverts one module of two |
    | a cycle, an unknown dependency, a module name used twice (`module_graph`) | no valid order of an install |
    | no `schema.lock`, or one that does not match the files (`schema_lock`) | the order is not proven; the install without a lock goes. A module of migrations only needs none |
    | a file that creates another object (`file_object_name`) | `schema refresh` loses the link of file and object |
    | one object declared twice, or named like a state table (`unique_object_names`) | a module silently takes the table of another |
    | an object without the prefix of its module (`module_prefix`) | `schema refresh` silently deletes its file, exit 0 |
    | an undefined or malformed `${VAR}` (`variables`) | fails in the middle of a deploy |
    | `SET` in a SQL file (`no_set`) | the runner refuses it anyway; support is reconsidered in v0.2 |
    | an alias used twice or not one word (`migration_aliases`) | an ambiguous takeover |

  - **A rule** is everything else. It has one setting, `level`: `error` fails `lint` and
    `check`, `warning` is reported and does not fail them, `disabled` turns it off
    (not `off`: YAML 1.1 tools such as PyYAML read it as `false`). The level is set once
    per project. Rules never run in `install`, so they never stop a deploy.

    ```yaml
    rules:
      layer_order: error              # short form: only the level
      stream_consumed: disabled
      single_writer:                  # full form: the level next to the parameters
        level: warning
        scope: raw
    ```

    `enabled` goes. There is no level per object and no flag that changes what fails.
  - **An exception** only says "do not check here": `-- +modhouse allow <rule>: <reason>`
    on a statement of a migration, `exempt` of a policy for a kind of object. A rule name
    that does not exist is an error, in `exempt` too (a typo is silently ignored today).
  - **Default levels:**

    | Default | Rules |
    |---|---|
    | `error` | `on_cluster`, `idempotent_ddl`, `migration_order`, `destructive_change`, `rename_of_view_source`, `alter_of_templated_object`, `hidden_secret`, `schema_lock_current`, `module_dependencies`, `module_visibility`, `no_foreign_writes`; of M0b: `mv_on_replace_rmv` |
    | `warning` | `non_idempotent_statement`, `materialize_after_add`, `one_view_per_stream`; of M0b: `duplicate_stream_group`, `dict_query_qualified`, `file_encoding`, `empty_migration`, `down_roundtrip` |
    | `disabled` | the data model, turned on by a project: `naming`, `layer_order`, `aggregate_target`, `stream_consumed`, `single_writer`, `unread_objects`, `stream_errors`, `public_documented`, `public_tested`, `public_contract` |

  - **Fixes of existing rules:**
    - `on_cluster` also checks migrations (it sees `schema/` only). The
      list of verbs is checked first: `SYSTEM REFRESH VIEW` has no `ON CLUSTER`, and
      statements about an object placed on one replica (RMV) follow its policy;
    - `idempotent_ddl` also covers a plain `CREATE VIEW`. A new rule
      `non_idempotent_statement` reports `RENAME`, `EXCHANGE` and `INSERT` (a re-run from
      the first statement swaps the tables back or duplicates rows, and they have no
      idempotent form);
    - `materialize_after_add`: not raised for a table created by the same new migrations
      (it has no old parts, and the advice is a heavy mutation);
    - `hidden_password` renamed `hidden_secret` (it is not only about passwords), and it
      also reads `ALTER`, not only `CREATE`;
    - `rename_of_view_source`: `Up` sections only;
    - `unread_objects`: a reference of an engine counts as a read (a `_local` table
      behind `Distributed` is reported as dead today);
    - `stream_errors`: a set `*_skip_broken_messages` counts as handling bad messages;
    - `raw_single_writer` merged into `single_writer` with a parameter `scope: raw | all`
      (one table was reported twice);
    - `forbidden_names` moved into `naming` as its parameter `forbidden`, `test_` out of
      its defaults (a business table `test_results` is refused today);
    - `layer_dependencies` renamed `module_dependencies`: it checks the boundaries of
      modules, and `layer_order` checks layers.
  - **Moved from v0.2:**
    - `module_visibility`: `visibility: private` is accepted and does nothing today;
    - `no_foreign_writes`: ownership is the key feature of the product;
    - `destructive_change`: new migrations with `DROP TABLE`, `DROP COLUMN`, `TRUNCATE`,
      a re-created table or a `DROP` of an external-engine table need
      `-- +modhouse allow destructive_change: <reason>`. A check of CI, with `--base-ref`;
      `plan` and its JSON show what is destructive. `install` does not refuse.
  - **`validate` renamed `lint`** (decided 2026-11-23), before M1 fixes the names of the
    commands in the contract: `lint` reads files, `test` runs the tests of the modules,
    `check` is the whole CI of a project, `verify` compares a live database. `validate`
    read like a synonym of `verify` and of `check`, and a reader who ran it believed
    the tests and the consistency had run too. No alias: there is no release to keep.
  - **The other names of commands, settled before M1 fixes them** (decided 2026-11-23, no
    aliases):
    - **`new migration` and `migration rebase` are removed**, with the groups `new` and
      `migration` and `internal/project/newmigration.go`. Their names suggested that
      ModHouse generates the code of a migration, which it does not, and fewer commands are
      better. A migration is a file its author creates
      (`$(date -u +%Y%m%d%H%M%S)_add_discount.sql`); the docs give the name and the
      markers. The errors of `migration_order` and of an out-of-order `install` name the
      version to exceed and say to rename the file, with its `tests/migrations/<version>/`
      after stage T.
    - **`dump` becomes `schema dump`**, next to `schema refresh`.
    - **`rollback VERSION` becomes `rollback --from VERSION`** (that version and newer, as
      today). `install --to V` keeps V applied, and the bare `rollback V` read as "back to
      V" while it reverts V too. The guide FROM_GOOSE maps `goose down-to V` to it by
      mistake: goose keeps V, so the equivalent is `--from` with the version after V.
      Revised by M3a (2026-11-25): `rollback --to V` keeps V, as `goose down-to`.
    - **Not taken:** `adopt --dry-run` (`plan --adopt` already shows it, and a plain adopt
      runs no SQL); `unlock` refusing a live lock (with `lock.ttl` of 1 h it is needed
      right after a crash, while the lock still looks alive); `MODHOUSE_BASE_REF` (the ref
      differs by situation: `HEAD`, `main`, the SHA of a pull request).
    - **Done 2026-11-24:** the commands and `internal/project/newmigration.go` are gone;
      the e2e test names its migration by the UTC time; the errors say "rename it to a
      version above N". `rollback` takes no argument any more, only `--from`.
  - **Dropped from the plans:** `external_engines_tagged` (the default policy tags the
    streaming engines) and `single_consumer` (`one_view_per_stream`, then own rules).
    Not taken, after the review of rules of other tools (2026-11-23): `Nullable` in a key
    (the server refuses it by default), checks of codecs and engine settings (`schema
    refresh` runs the DDL on a real server), coverage percentages and limits on `JOIN`s
    (a matter of taste), freshness and quality of production data (monitoring), Kafka
    consumers against partitions (only the broker knows them).
    Dropped after a second review (2026-11-23), because each can fail a valid project:
    - `migration_rerun`: the playbook's own `EXCHANGE TABLES` is swapped back by a second
      run and a second `RENAME` fails (code 57); `non_idempotent_statement` warns of both;
    - `stream_group_per_env`: one group in several environments is normal when their
      brokers differ, and ModHouse does not see the brokers;
    - `migration_flow_order`: the order of statements in a migration can be on purpose,
      and the text does not tell it from a mistake; order C covers an install;
    - functions of a view against the engine of its target in `aggregate_target`: a table
      of guesses about compatibility. The rule stays as it is;
    - `raw_retention`, **removed from the code** with its parsing of `TTL` and intervals
      (`ttl`, `parseInterval`, `unitSeconds`, `isRaw`, about 100 lines), its parameters,
      test data and docs (CONFIG, DESIGN, POLICY, DWH_LAYERS, GUESSES). A raw layer without
      `TTL` is often right (replay, audit), retention is a decision of the business, and
      it can be done without `TTL` (`DROP PARTITION` on a schedule). On the DDL of 26.10
      the rule passed a `TTL` that only moves or recompresses rows or deletes some of them,
      and failed a valid `TO VOLUME` after 1 day with `DELETE` after 365 under `min: 7 DAY`.
      A project that requires a `TTL` writes it as an own rule (v0.2, "Own rules").
  - **Kept despite doubts, each configurable by its level:**
    - `one_view_per_stream`: a warning by default: a later view can miss the backlog, but
      two views on one stream are common in working schemas;
    - `stream_consumed`, `single_writer`: disabled by default, an application may write into a stream
      directly and several views into one table can be on purpose;
    - `stream_errors`: besides `*_skip_broken_messages`, check on the matrix what mode
      `stream` writes for a bad message without a view that reads `_error`. If it writes
      rows of defaults, the rule also requires that handling;
    - `public_tested`: counts a contract file of the module; scenarios and contracts of
      a consuming module are Later.
  - Accepted when each finding of the review is a test that fails without its fix; every
    rule has a default level; no rule stops `install`; a project error cannot be
    configured and stops every command before any change;
    `examples/shop`, the corpus and the adoption rehearsal pass or list each new finding with its
    reason; spec CONFIG, MODULE_FORMAT, TESTS_FORMAT and DESIGN ("Validation rules")
    updated; ci-local green.
  - **Stage M0 done 2026-11-24:** `ci-full` green on the 16 environments.
    `TestDistributedOnShards` was run on the two shards of 26.10 without each half of
    the fix of the probe: without the shards it fails 6 runs of 6 (schema refresh
    refuses the valid schema), without the Distributed table of another database 2 of 2
    (the probe writes a row into it); with the fix it passes.
  - **Done 2026-11-24 (project errors, levels, exceptions, fixes, `lint`):** twelve
    project errors, `unclosed_quote_or_comment` new; `install`, `plan`, `adopt` and
    `reapply` run only them. One `level` per rule, short and full forms, `enabled`
    refused with a hint; the data model disabled by default (`examples/shop` turns on
    what it passes). `module_dependencies` and `public_contract` of level warning report
    without failing (`WARN` cases, contract warnings). Exceptions: `allow` of a policy
    (the key `exempt` renamed `allow`, decided 2026-11-24: one word for both) and
    `-- +modhouse allow <rule>: <reason>` before a statement of a migration, a cosmetic
    edit of an applied one; a malformed one is a project error (`section_markers`).
    Every fix above has a test that fails without it. Server facts asked on the way
    (SERVER_FACTS, addendum 2026-11-24): the commands of a refreshable view take no
    `ON CLUSTER`; the `*_skip_broken_messages` of Kafka, RabbitMQ and NATS exist and
    FileLog has none; in error mode `stream` a bad message is a row of defaults with
    `_error`, so `stream_errors` asks each view of such a stream to read `_error`.
    `examples/shop` and the corpus pass; the new findings of the golden projects are
    true ones (a view of one module writing into a table of another, a view ignoring
    `_error`). `PlannedRules` and `raw_retention` are gone.

- **M0a. `schema refresh` that cannot write a wrong schema** (review of 2026-11-23, every
  case reproduced on 26.8 single). Today it can exit 0 with a wrong result, and `modhouse
  check` misses some of them: `EMPTY` of an RMV lost after an `ALTER`; a committed
  migration left out with `--base-ref HEAD`; a column of `main` written into a branch
  without its migration; a view that needs a function only a migration created, which
  passes while the function stays on the test server. An ordinary `DROP TABLE` or `RENAME
  TABLE` in a migration fails it with a misleading error, although the playbook says it
  removes the file.
  - **One proof, called from two places** (decided 2026-11-23, no new command). On 26.8 a
    column added by hand to a schema file, with no migration: `schema refresh` exited 0
    and left the file, `check consistency` exited 2, and `modhouse check` failed in `test`
    and never ran `consistency`, so it named the wrong cause.
    - `schema refresh` always ends with `schema(REF) + migrations == a fresh install of
      the written schema`, over every object, also when no file changed. It is the
      comparison of `check consistency`, moved to one place and called by both.
    - **A hand edit is not overwritten:** a file that differs from what the migrations
      give fails refresh (exit 2) with the diff and the advice to write a migration or
      revert the edit, because rewriting it would silently lose the author's work.
    - `modhouse check` runs the proof on its own, since CI cannot rely on the author having
      run refresh, and **before the tests**: `lint`, `consistency`, `install`, `test`. Tests
      do not run on a schema that is not proven, and a failure names the real cause.
    - **Not taken:** a separate step or command that regenerates the schema in `check`
      (`schema_lock_current` already finds a forgotten refresh in `lint`, without a
      database), `check --fix` (it is `schema refresh && check`), a commit by a CI bot (a
      write token next to the SQL of a pull request). A job that publishes the output of
      refresh as a patch is a recipe of the example M6, not a feature.
  - **The written files are always proven.** The written `schema/`
    is installed into a second scratch database and every object compared. The shortcut
    for a file "the install ran" goes: after `REPLACE TABLE`, which the history does not
    know, it kept the old file next to a new lock entry. `sqlfile.History` also learns
    `REPLACE TABLE` and a `DROP` of several tables; a statement it cannot follow makes the
    object come from the server, never from a stale definition.
  - **`schema.lock` records the last migration it includes**, per module (a new lock
    version):
    - rule `schema_lock_current`: `lint` and `modhouse check` report a migration the lock
      does not include, without a database and whatever the `--base-ref` (the forgotten
      refresh). `install` does not refuse it;
    - refresh refuses a `REF` whose schema does not include its own migrations (pick an
      earlier ref) and a `REF` with migrations HEAD lacks (rebase the branch first).
  - **`DROP` and `RENAME` by a migration:** the file of a dropped object is removed, a
    renamed object moves to a file of its new name, as the playbook says. A file in
    `schema/` with no object and no migration behind it is refused with that reason,
    not as "not an object of the database".
  - **What the server does not store is kept:** `EMPTY` of an RMV comes from its
    definition after an `ALTER`, and the query settings of a `CREATE` that the object
    needs to be created again (`allow_suspicious_low_cardinality_types`, code 455 today).
  - **Objects refresh cannot model are refused:** `CREATE FUNCTION` in a migration until
    functions are supported (v0.2), and with `--module`, a migration that changes an
    object of a module not refreshed.
  - **Bounded and clean:** the wait for the first refresh of an RMV has a timeout and
    names the view (a source unreachable from CI gave no answer in 200 s); scratch
    databases are dropped after a failure and a signal, and those of a killed run are
    found and reported by the next one.
  - **`ALTER` of an object with placeholders** (moved from v0.2, "Slots of a templated
    definition"; `MODIFY SETTING`, `MODIFY QUERY`, `ADD` / `MODIFY COLUMN`, `MODIFY TTL`,
    `MODIFY COMMENT`). The file is the DDL of the server after the `ALTER`s, with each
    placeholder put back by position (`ddl.Template`): from the definition where the
    server still shows that slot, from the `ALTER` that wrote it last where it changed.
    The semantics of `ALTER` are never recomputed outside the server. A slot that cannot
    be placed is refused with the object and the line, and the rule
    `alter_of_templated_object` narrows to those cases. The proof installs the written
    file and compares it with the migrated object.
  - Accepted when every case of the review is a test that fails without its fix, on both
    topologies; after any successful refresh a fresh install of the written schema equals
    the migrated database; a hand edit of a schema file fails refresh and fails `check`
    in `consistency`, before `test`. The corpus and `examples/shop` pass; spec CLI and
    MODULE_FORMAT, DESIGN ("Schema refresh") and the playbook updated; ci-local green.
  - **Done 2026-11-24:** `schema.lock` version 6 records `migration`; rule
    `schema_lock_current`; `BaseRefError` for a base ref that leaves out its own
    migration or has one HEAD lacks. One proof after every refresh, the `Diff` of `check
    consistency` over every object of the refreshed modules, also when nothing changed;
    a file kept verbatim that does not reproduce the history fails with the advice of a
    hand edit (decided 2026-11-24: refresh and `check consistency` name the edited file;
    a hand edit of an object a migration changes too is rewritten, `schema/` is not
    edited by hand, POLICY; no header in the files, which would be wrong for a module
    installed nowhere yet). `modhouse check` runs lint, consistency, install, test.
    `sqlfile.History` reads `DROP` of several names, `DETACH`, `REPLACE TABLE` and
    `ATTACH` (the object then comes from the server); a dropped object's file goes, a
    renamed one moves to its new name in the folder of the old one, a file with no object
    and no migration is refused with that reason. `EMPTY` and the settings of a query of
    a `CREATE TABLE` come from the definition. `UnmodeledError`: `CREATE FUNCTION` in a
    migration (the corpus schema Laminar creates its functions in its own tool only),
    and with `--module` a new migration or a change of a module not refreshed. The wait
    for a first refresh watches `system.view_refreshes` (one minute, a warning naming
    the view); scratch databases are named by their UTC time and those older than an
    hour are reported. `ALTER` of an object with placeholders: `ddl.TemplateAll` over
    the definition and the `ALTER`s, `alter_of_templated_object` narrowed to what it
    cannot place. Server facts: SERVER_FACTS addendum 2026-11-24 (what refresh keeps).
    **Time** (measured on `examples/shop`, CLI
    on ClickHouse 26.10, three runs each): with a new migration 6.3 s before and after
    (both installed twice); with nothing changed 3.9 s before, 6.0 s after (the proof
    always installs twice now). A review of the size of the stage (about 920 lines of
    code) kept every part: each fixes a result that was wrong without a word, or an
    object that could only be created again (losing its rows) to pass refresh (a table
    with a placeholder changed by any `ALTER`, a table that needs a setting of a query).
    **Stage M0a done 2026-11-24:** `ci-full` green on the 16 environments.
- **M0b. New rules and checks** (decided 2026-11-23, after a review of the rules of other
  ClickHouse tools, dbt and SQLMesh). Each catches a concrete breakage; its fact comes
  from the server or the lock and is tested on the matrix before the rule is written.
  Each has a level (M0); the default levels are listed there.
  - `file_encoding`: a SQL file is valid UTF-8. Not a project error: the server executed
    a migration with invalid UTF-8 in a literal (26.8).
  - `empty_migration`: a migration without statements (it is executed and journaled).
  - ~~`name_case_collision`~~ (a warning): names that differ only in case. The server accepts them; their
    files collide on the case-insensitive file systems of macOS and Windows. **Dropped
    2026-11-24:** the project error `unique_object_names` already refuses a schema file
    whose object differs only in case from another; an object only a migration creates
    has no file to collide until `schema refresh` writes one, and then that error finds it.
  - **Public objects of a module:** an optional `public:` list in `module.yaml`, checked by
    `module_dependencies`. With it, other modules read only the objects listed; without
    it the module stays open.
  - `duplicate_stream_group` (a warning): two stream tables of the project with one topic
    and group silently share the messages; during a move to a new table it can be on
    purpose.
  - `mv_on_replace_rmv`: no materialized view on the target of an RMV without `APPEND`.
  - `dict_query_qualified`: the tables in the `QUERY` of a dictionary name their
    database, or it loads only for a user whose default database matches.
  - `down_roundtrip`: `Up → Down → Up` of new migrations that have `Down`: the schema returns to the
    base, then to HEAD. The schema only.
  - Accepted when each rule has a violating and a passing golden case and a test of its
    server fact; examples, corpus and adoption rehearsal pass or list each new finding; spec CONFIG,
    MODULE_FORMAT, TESTS_FORMAT and DESIGN updated; ci-local green.
  - **Done 2026-11-24:** `file_encoding` and `empty_migration` (warnings; an empty or
    missing Down is not reported, it stops a rollback). Facts: SERVER_FACTS addendum
    2026-11-24 (the rules of M0b). No new finding: `lint` of `examples/shop`, and the 298 SQL
    files of the corpus are valid UTF-8 and none is without a statement.
  - **Done 2026-11-24:** `mv_on_replace_rmv`, `duplicate_stream_group` (Kafka; the
    broker list is part of the key, so one group on two clusters is not reported; a
    named collection is not read) and `dict_query_qualified` (the fact is stronger than
    written above: `DB` of the source does not help, only a qualified name or the
    default database of its user). `dict_query_qualified` reads the schema files: the
    canonical DDL of the lock drops the own database, and on it the rule reported the
    qualified query of `examples/shop`. No new finding in `examples/shop` and the corpus
    (no dictionary with `QUERY`, no refreshable view, one Kafka table). The golden
    project `layers` has a true finding: two views export the target of a refreshable
    view without `APPEND` into Kafka.
  - **Done 2026-11-24 (public objects):** `public:` replaces `visibility` (decided
    2026-11-24: one key; `public: []` is a private module, the old key is refused with
    a hint). `module_dependencies` fails a read of an object of another module that
    its list does not name; `module_visibility` refuses a listed name the module does
    not declare and a `depends_on` of a module with `public: []`.
  - **Done 2026-11-24 (`down_roundtrip`):** in `check consistency`, for a module whose
    new migrations all have Down (decided 2026-11-24: Down stays optional, a module with
    a new migration without one is not checked, with no warning; the newest-run suffix
    of rollback would need a reference of base plus the older new migrations). Down in
    database A, compared with the base installed into a third database over the objects
    of those modules, then Up again compared with the fresh install; a failed Down or Up
    is a finding. The third install costs a base install only when a module qualifies.
  - **Stage M0b done 2026-11-24:** `ci-full` green on the 16 environments. The rules
    ran on `examples/shop` and the corpus.

### v0.1 integration — ModHouse called by programs (before the v0.1.0 release)

Why (decided 2026-11-23): applications, admin APIs and CI call the binary, and there is no
public Go API, so its output is the interface. Today a wrapper cannot rely on it: a failed
`install --format json` prints nothing on stdout (the steps already done are lost), a
failed auto-verify prints an ordinary plan, the cause is text on stderr, and a lost answer
of the server is journaled as `failed` although the statement may have run. The format
changes before the release, while no released version has to stay compatible.

- **M1. One machine contract.** With `--format json` stdout holds exactly one JSON
  document for every outcome, a failure included:
  `{format_version, command, ok, run_id, result, error, messages, steps}`.
  - **Three channels:** stdout is the result only, stderr the logs and diagnostics, the
    exit code the outcome (0 success, 1 could not run, 2 findings). The final error is in
    both the document and stderr. With `--log-format json` every line of stderr is JSON,
    the final `error` and `hint` included (they were plain text before M1).
  - **Exactly four levels** everywhere (`--log-level`, logs, JSON): `error`, `warning`,
    `info`, `debug`. Done (2026-11-24): `--log-level` takes `warning`, keeps `warn` as
    its synonym and refuses offsets such as `info+2`; the log and JSON print the four names.
  - `messages`: every `error` and `warning` of the run and the `info` notes of the checks,
    each with a code and its place. `--log-level` filters stderr only, so the document
    does not depend on it (warnings exist only in the log today).
  - Every violation has the level of its rule (M0): `error` exits 2, `warning` does not.
  - Every command answers in JSON, `version`, `unlock` and usage errors (a bad flag,
    before the command runs) included.
  - `MODHOUSE_FORMAT` sets the format once for a pipeline. The behaviour never depends on
    detecting a CI from the environment.
  - **`modhouse check` always runs every step**, in the order of M0a. `--only` and `--skip`
    (planned earlier) are dropped on 2026-11-23: a pipeline with parallel jobs, each with
    its own ClickHouse, runs the commands themselves: `lint --base-ref`, `check consistency
    --base-ref`, `install && test`. The last job needs no `--base-ref` and works on a
    shallow clone (checked on 26.8). The cost is two JSON documents in that job.
  - `--report json=PATH` also writes the document to a file: a readable log and a
    machine artifact from one run.
  - `result` is the report of the command as today.
  - `error`: a stable string `code`, `message`, `hint`, and where known the stage, module,
    version, file, statement index and line, and `clickhouse_code`. A test requires a code
    for every error type of the engine. Initial codes cover bad config, unavailable
    database, lock conflict, edited applied migration, order violation, SQL failure and
    schema difference.
  - `steps`: what the run did, kept on a failure, each with the outcome `applied`,
    `failed` or `unknown` (the answer of the server was lost: the statement may have run).
    The journal records the unknown outcome too, instead of a plain `failed`.
  - **Applied migrations without a file** are a warning of `plan`, `install` and `status`
    (decided 2026-11-23, from Flyway's `future` and `missing`). An older release over a
    newer database, or a lost `migrations/` folder, says `nothing to do` today. The two
    cases are named apart: newer than every file, and missing from the middle of the
    history. The exit code does not change, because rolling an application back to its
    previous release must not be blocked.
  - No secrets: `message` comes only from the redacted error text. The original
    `clickhouse.Exception` (reachable through `errors.As`, with the values of variables)
    gives the code and nothing else.
  - Accepted when a wrapper tells the main causes apart by `code` alone, on a real cluster
    with the connection cut in the middle of a migration.
  - **Settled in the review of 2026-11-24:**
    - One place per fact: a fact of a command is in `result`, and `messages` projects it
      (one function per report: the only code that knows the reports, so the renderers of
      M5 stay thin); the log carries only the facts no result has (an untested release, a
      lock taken over, the probes). A fact is logged or reported, never both.
    - The final error is `error` (why the run stopped, its `code`) and also the last entry
      of `messages`, for the annotations of M5.
    - One classification: every error has a `Code()`; the exit code follows from the code.
    - `steps` are the journal events of the run (an option of the Engine of the command,
      not of scratch engines), kept when the write to the journal fails.
    - `unknown`: no answer after the statement was sent (a broken connection, a cancel, a
      lost lock) or `TIMEOUT_EXCEEDED` (159, the server keeps running the task); any other
      exception of the server is `failed`.
    - Found on the way and fixed first: the error of a DSN that is not a URL repeated it
      with the password; `database/sql` resent a statement whose connection broke after it
      was sent (clickhouse-go answers `driver.ErrBadConn`), now the statements of a file
      run on a connection of their own.
    - For H16: the writes of the lock and the journal still go through the pool, and the
      same retry can resend them.
    - For M5: JUnit lists passed cases, which `messages` does not hold; settle there
      whether they become `info` messages or JUnit reads the result of the tests.
  - **Done 2026-11-24** (commits `0d4cf63` … `d88f8bc`):
    - The DSN without its password in errors; the statements of a file on a connection of
      their own (no resend by `database/sql`).
    - One document from `Execute` for every outcome and command (`version`, `unlock` and
      the errors of cobra included); `--format` read from the arguments before cobra, so
      an error of usage is a document too; `MODHOUSE_FORMAT`; `--report json=PATH`;
      `run_id` per run, the last part of the owner of the lock.
    - Package `errcode`: a registry of error codes, each a finding (exit 2) or not (exit
      1); `server.Describe` gives `code`, `message`, `hint`, `clickhouse_code` and the
      place (`runner.StatementError`); the finding marker and `ExitError` are gone; the
      steps of `modhouse check` are `checks` with the same `error`. No `stage` field yet:
      no error knows its stage.
    - The four level names in the log; `errcode.Warning` with a code of the registry of
      warnings (forbidigo refuses a direct `Warn`); `--log-format json` writes the final
      error as a record.
    - `messages`: the warnings of the log, the projection of the result, the final error
      last. `TestErrorCodes` checks both registries against the code and the tables of
      CLI.md.
    - `steps` from the journal events of the Engine of the command; the journal action
      `unknown`, error code `outcome_unknown`.
    - Applied versions without a file: `applied_newer_than_files`, `applied_file_missing`.
    - `modhouse check` never had `--only` / `--skip`: nothing to drop.
    - Accepted by `TestContract` (e2e, every environment): the codes of a bad config, an
      unavailable database, an SQL failure with its place, edited and out-of-order
      migrations, databases that differ, the connection cut by a proxy in the middle of a
      migration (`outcome_unknown`, journal `unknown`, the re-run completes), and on a
      cluster the lock held by another run.
  - **Stage M1 done 2026-11-24:** `ci-full` green on the 16 environments.
  - **Review of the codes 2026-11-24:** the registry follows what a program does about
    an error (29 codes, was 42): fix the invocation or the environment, fix the project,
    wait and run again, find out first, the server, a decision about the state, the
    verdict of a command, `unexpected` (was `internal`, which promised a defect for a
    cause from outside). A refused connection is `config_invalid` only for the codes of
    credentials, database and access (516, 81, 497: checked on the server), otherwise
    `database_unavailable`. `modhouse check` fails with the error of the step that did
    not pass (`check_failed`, `check_error` gone). `adopt` of an installed module or one
    without schema/ and a base ref that is no base exit 2 now, as the refusals beside
    them. The codes of messages are the codes of errcode, the rules and `note`, checked by
    a test; a rule of consistency keeps its name at level error too.
- **T. Tests as files** (decided 2026-11-23, right after M1: the fixtures of the e2e pin
  its output, and M2 onwards get them). The primary users work in SQL and CSV, so a test
  is a folder of ordinary files, with no format to learn. No format is copied one to one
  and none is compatible: the CSV named after its table is from dbt seeds, a query with
  its expected result from ClickHouse's `.sql` / `.reference`, one case per folder from
  the fixtures of git-cliff, `--update` from snapshot tests.

  ```
  modules/<module>/tests/
    contracts/
      v_orders.csv                 # name,type: the columns required
      v_revenue.csv
      v_revenue.sql                # a query, only for a parameterised view
    scenarios/
      <any_name>/
        given/                     # run in the order of the numbers
          01_customers.csv         # the file name after the number is the table
          02_reload_dictionary.sql
          03_raw_orders.jsonl
        expect/
          enriched_rows.sql        # a query
          enriched_rows.csv        # its expected result
          no_negative.sql
          no_negative.csv          # only a header: no rows expected
          missing.sql
          missing.error            # the name of the error: UNKNOWN_TABLE
        teardown.sql               # optional
    migrations/
      <version>/                   # a migration of the module
        given/01_orders.csv        # data in the schema before the migration
        expect/backfilled.sql
        expect/backfilled.csv
  ```

  - **Types of tests:** smoke, contracts, scenarios, layer dependencies, and tests of a
    migration (a scenario around one migration). The YAML of contracts and scenarios is
    replaced; no compatibility is kept before the release. Unchanged: the place of
    scenarios, the cleaning of tables, `test_environment: true`.
  - **`given/`** is one ordered list: `.csv` (`CSVWithNames`) and `.jsonl` are loaded into
    real tables, so views fire and nothing is mocked; `.sql` is executed. It replaces
    `setup`, `fixtures` and `after_fixtures`. Loading sets
    `input_format_skip_unknown_fields = 0`: by default the server silently drops a column
    with a typo, and the test checks other data than its author wrote (a defect of today).
  - **`expect/`:** the server prints the result as `CSVWithNames` and it is compared **as
    text**, in one mode, with no conversion of values in ModHouse. Row count and order
    count, so a query needs `ORDER BY`.
  - **Output settings are fixed by ModHouse**, because a profile or a release changes the
    text: delimiter, `NULL`, trailing zeros of decimals, date format, booleans, line end,
    tuples in one column, `output_format_json_quote_64bit_integers = 0`,
    `print_pretty_type_names = 0`, `session_timezone = 'UTC'`. With them all types probed
    print the same on 25.5 and 26.10 (integers to 256 bits, `Decimal`, strings with line
    breaks, dates, IP, `Array`, `Map`, `Tuple`, `Nullable`, `JSON`, `Variant`, `Dynamic`,
    geo types).
  - **What the author settles in the query** (TESTING guide): aggregate states through
    `-Merge` or `finalizeAggregation` (the bytes of `uniqState` differ between releases),
    `round` for floats, `hex` for binary strings, no raw `now()` / `rand()`, `arraySort`
    for `groupArray`.
  - **`given/` and `expect/` go through `connection.http_url`**, the HTTP client that
    `modtest` already has, because over the native protocol the driver does not return
    the text of a format. It is required only by projects with scenarios or tests of a
    migration; `install` and the deploy never use it. Contracts stay on the native
    protocol.
    - Every request sets `wait_end_of_query = 1`: without it a query failing in the middle
      of its result can answer status 200 with the error in the body (25.5). With it: 500
      and no partial rows (25.5, 26.10).
    - Data files are the body of the request, so a `;` in them needs no care. The code of
      an error comes from the header `X-ClickHouse-Exception-Code`, its name from
      `errorCodeToName`.
    - No sessions: `SET` stays refused (`no_set`), settings go into `SETTINGS`. One
      scenario uses one address, so it reads from the node it wrote to.
    - **Not taken:** `SELECT formatRow('CSV', *) FROM (<query>)` over the native protocol.
      It rewrites the author's SQL, silently loses the row of `WITH TOTALS`, and cannot
      wrap `SHOW`, `DESCRIBE` or `EXISTS`.
  - **`modhouse test --update`** writes the actual results of scenarios, running each
    query twice and refusing a result that differs. **`check consistency --update`** does
    the same for the tests of a migration, which only it runs. The full `check` has no
    such flag: it is what CI runs, and CI writes no files.
  - **Contracts** run `DESCRIBE` of the object, or of the query in `.sql` for a
    parameterised view: it proves that the object compiles and gives the types in one
    step. Declared columns must exist with exactly that type; others are allowed. A
    parameterised view without a query is an error (25.5 describes it as no columns).
  - **Tests of a migration** (moved from v0.2, decided 2026-11-23): a wrong backfill, lost
    rows, a cast that fails on real values. Run by `check consistency` on its upgrade path
    (`schema/` of the base ref, then the new migrations; `install --to` is not needed): in
    one pass over the new migrations in order, before a migration with a test the tables
    declared in `schema/` are truncated, as before a scenario, and `given/` runs, then the
    migration, then `expect/`. On
    a cluster the replicas are synchronised before `expect/`.
    - A test runs while its migration is new relative to the base ref; after the merge
      the folder stays as documentation, because `given/` fits the schema of its time.
    - It catches only what the author put into `given/`. Without `--base-ref` these tests
      are skipped with a note.
    - A folder whose version has no migration in the module is a project error: a
      migration renamed by hand must not silently lose its test.
    - In v0.2: `--all-migration-tests`, checks after `Down`, rule `data_migration_test`.
  - **e2e of ModHouse itself:** `testscript` (`.txtar`: the commands, the project files
    and the expected output in one file) under `go test`, on the real binary against a
    real ClickHouse; output and exit code are compared, changing values (`run_id`, time)
    replaced by placeholders. Faults that need control of a cluster stay Go tests.
  - **Settled in the review of 2026-11-24:**
    - A scenario runs entirely over HTTP, the truncation and `teardown.sql` included: one
      address, and the native connection is not used by it. A test of a migration is the
      same run with the migration between `given/` and `expect/` (a hook around a
      migration in the scratch install, like `AfterBase`).
    - `.sql` files of a test are split into statements as migrations are, and a failure
      names the file and the statement; `SET` is refused (over HTTP without a session it
      would act on its own request only).
    - A file under `tests/` that is not of the layout fails rule `test_layout` (level
      `error`: lint and check, never a deploy, which a test file cannot break): the YAML
      of before, a typo in an extension, an `expect/` query with no result (except under
      `--update`), a result with both `.csv` and `.error`. No code for the old format.
    - `--update` writes only `.csv` of queries that succeed and leaves unchanged files
      alone; an `.error` is written by hand, so a typo never becomes an expected error.
    - When an expected `.csv` differs from the result only by CRLF or a BOM, the failure
      says so; nothing is normalised.
    - `DESCRIBE` of a contract sets `print_pretty_type_names = 0`, which prints a nested
      type on one line.
    - e2e on `testscript` comes first, `TestCLI` converted whole; the files of a script
      get the placeholders of `chtest` (`@on`, `@replicated`), `[cluster]` conditions
      cover the differences, the scripts run with limited parallelism.
  - Docs: TESTS_FORMAT, TESTING guide, CLI; `examples/` and `testdata/` rewritten. The
    comparison and the output settings are prototyped first, across the whole matrix.
  - Accepted when `examples/shop` passes in the new format, with a backfill and its test;
    a typo in a fixture column, a wrong expected row, an unstable query under `--update`
    and a backfill with a wrong expression each fail with a clear message, on both
    topologies; results are identical on every release of the matrix; ci-local green.
  - **What was built (2026-11-25), beyond the plan above:**
    - `TestOutputText` prints every type over HTTP and compares a golden file on every
      release and under the profile of `SERVER_CONFIG=odd`, which now changes the output
      (delimiter, `NULL`, CRLF, `iso` dates, booleans, decimal zeros, JSON quoting, pretty
      types): the defaults of 25.5 and 26.10 differ for a tuple and for 64-bit integers in
      `JSON` (SERVER_FACTS.md).
    - The loading of `given/` also pins `async_insert = 0` and
      `distributed_foreground_insert = 1`: a profile must not make the rows appear after
      the INSERT answers.
    - A contract of only a header checks that the object compiles (the `compile` check
      of before).
    - The test of a migration waits for the mutations of its migration and fails at once
      with `latest_fail_reason` when one fails (a cast that fails on real values), and
      runs `SYSTEM SYNC REPLICA`.
    - `check consistency` always has a base ref (`--base-ref` is required): no note for
      tests skipped without one. A module new at HEAD is bootstrapped from `schema/`, so
      the tests of its migrations do not run.
    - `examples/shop` holds a test of its status migration (old orders get `new`); its CI
      compares with HEAD, where that migration is not new, so the backfill with a wrong
      expression, `--update` and the failing cast are accepted by
      `e2e/testdata/migrations.txtar` on every environment instead.
  - **Stage T done 2026-11-25:** `ci-full` green on every environment.
- **M2. Runs: identify and investigate a deploy** (decided 2026-11-25, after five reviews of
  the plan of 2026-11-23). A deploy is identified and read back from the server, not
  reverted.
  - **`run_id` in `modhouse_versions`** (additive), on every event: the identifier of
    the JSON document, of the owner of the lock and of the marker below. In the journal
    before switching migrators, so that the history records runs. `status`
    shows it (JSON always, text next to a `failed` or `unknown` event); the text of a
    failed command prints `run <id>`.
  - **The marker of every statement:** `log_comment` gains `run`, `section` and
    `statement` (`tool` stays first). `log_queries` is not forced: a profile may turn it
    off on purpose.
  - **A guide instead of a report in the code:** "If a deploy fails" in
    MIGRATION_PLAYBOOK, with the queries that read a failed run by its `run_id` (query
    parameters, `{run:String}`): the distributed DDL queue (a statement `ON CLUSTER`,
    per host), `query_log` of all hosts (the rest), `system.mutations` (a backfill: its
    `QueryFinish` only queued the mutation). What a missing row proves (nothing for an
    `ALTER` of a replicated table, run by one replica of a shard); `query` is not read,
    it holds the values of variables. The path: read the state, fix the migration if a
    statement without an idempotent form already ran, run `install` again, then check
    the result (`modhouse diff` against the same commit installed into another
    database; `verify --ddl` in v0.2), not trust it. A test runs the SQL of the guide on
    a failed migration.
  - Accepted when the queries of the guide, given the `run_id` of a failed `install`,
    find the failed statement and its outcome per host on both topologies of the matrix;
    ci-local green.
  - **Done 2026-11-25:** the marker of every statement (M2.1; `ci-full` green, SERVER_FACTS
    addendum of M2: the marker reaches every host and the queue entries; without the
    analyzer `currentDatabase()` in `clusterAllReplicas` is the remote default
    database), `run_id` in the journal, `status` and the error (M2.2), the guide and
    `TestDeployFailureGuide`, which runs its SQL on a failed migration with a failing
    mutation (M2.3).
    A journal without `run_id` is not read: ModHouse has no deployment yet, and the table
    of v0.1.0 has the column. The first column added after a release needs it: `status`
    and the plan read the journal before `install` adds columns, and `rollback` /
    `reapply` do not add them.
  - **Stage M2 done 2026-11-25:** `ci-full` green on the 16 environments.
  - **Not taken (decided 2026-11-25):**
    - `rollback --last-run` / `--run`. ClickHouse has no transactional DDL: a run that
      failed midway leaves a state Down was not written for, Down of an `ADD COLUMN`
      drops what the new release wrote, a backfill and a `DROP` cannot be reverted, and
      a command for "revert the deploy" invites an automatic rollback, which VISION
      excludes. db-migrator.go, where the idea came from, promises an atomic release and
      rollback in one transaction, which ClickHouse cannot give. A failed deploy goes
      forward: idempotent statements, the migration fixed and run again, the result
      checked. `rollback --from` stays for stands.
    - A report of the statements in the code (after a failure, on a takeover of a stale
      lock, in `status`; about 700 lines): the case it serves is rare, and the guide over
      the marker gives the same facts from the server. It can be added later without
      breaking anything; so can a table `modhouse_statements`.
- **M3. `install --to VERSION`:** pending migrations of an installed module up to and
  including VERSION (staged rollouts, bisecting a failure, rehearsals of a takeover).
  - Refused before any change: a fresh database (it installs the schema of HEAD), an
    unknown version, a module not installed, dependencies in a state the target cannot
    run on. A target already reached is a no-op; a database past it is an error.
  - The auto-verify of today expects the objects of HEAD and would report those of later
    migrations as missing, so a partial run states in its result what was not verified.
  - `plan --to` and `--dry-run` show exactly what the run executes.
  - **Decided 2026-11-25:** VERSION cuts the history of every selected module by time
    (versions are unique timestamps; `--module` narrows), not the module of VERSION only.
    A database past it is an error, not a no-op: it can be relaxed later without breaking
    a pipeline. A module not installed is refused, the error names the installed ones
    for `--module` (a module without migrations cannot be dated, and a bootstrap installs
    the last version). With migrations left, the verification checks placement only
    (`partly_verified`; where an object should be is taken from its schema file, guess
    K11), because a later migration may create a missing object.
  - **M3 done 2026-11-25** (ddfba22): `install --to`, `plan --to`, `target_refused`,
    "Deploy in stages" in the playbook, `TestInstallTo` on both topologies.
- **M3a. `rollback --to VERSION`, symmetric with `install --to` and `goose down-to`**
  (decided 2026-11-25, revises the `--from` of M0). Every applied version newer than
  VERSION, newest first, in every module; VERSION stays applied. `--module a,b` selects
  those and the modules that depend on them (the reverse of `install`): a dependent's
  newer migration may use what is rolled back. Nothing newer is a no-op; a version no
  selected module has is `usage`. `--from` and `--across-modules` are gone: one model,
  "`--to V` is the history as of V", in both directions. The check of a Down roundtrip
  keeps rolling back one module from a version on, inside the engine.
  - Not solved by it: rolling a stand back from a branch to `main` when `main` got
    migrations with later timestamps after the branch; such a stand is rebuilt.
  - **M3a done 2026-11-25** (d4c6731): `TestRollbackTo`, the e2e script, FROM_GOOSE and
    MIGRATING map `goose down-to` and a "down" endpoint to it.
  - **Stage M3 done 2026-11-25:** `ci-full` green on 14 of the 16 environments; on both
    25.5 clusters `TestDeployFailureGuide` (M2) read the DDL queue while the server was
    removing old tasks, for longer than its retries (SERVER_FACTS, addendum of
    2026-11-11: minutes on a busy queue). Its queue check is now skipped on 25.x after
    the retries, the playbook points to `query_log` then; 25.5 cluster green again, the
    odd config green in `ci-commit`.
- **M4. Guide: from db-migrator.go — dropped 2026-11-25.** db-migrator.go was studied
  for comparison; nobody moves from it, and taking over from any tool is general
  (`adopt.previous`, aliases, `adopt.auto`). What stays is a fact of such histories,
  now in MIGRATING.md: a tool that records a rollback as a row with a flag needs the
  latest row of each version in `adopt.previous`, its own rows left out, and on a
  sharded cluster the `Distributed` table.
- **M5. CI reports — back to v0.2 on 2026-11-25** (moved from v0.2 on 2026-11-23). They
  check nothing: they show a finding on the line of a merge request instead of in the
  log. Nobody has asked for them, the JSON document of M1 already carries every finding,
  and a format added later breaks nothing. For v0.1: `jq` files (TESTING.md, "Findings in the
  merge request"; since M6 in `examples/starter/ci`), Code Quality and GitHub annotations
  from `--report json`, tried on a failing `lint` of a copy of `examples/shop`; CLI.md now
  says that a `file` is relative to `modules_dir` (a gap of the contract the recipe
  found). When it is done, as decided in its reviews:
  - thin renderers of `messages` and `steps`: `--report FORMAT=PATH`, repeatable, next to
    `json` (`junit`, `gitlab-codequality`), and `--format github`: the text of the result
    followed by one workflow command per message, properties escaped;
  - JUnit holds the tests only (a case per test of `test` and `check`: passed, failed,
    skipped; a suite per module; an error that stopped the run as one failed case); the
    findings of `lint` and consistency go to Code Quality;
  - paths from the root of the git repository (a project in a subfolder, as
    `examples/shop`), as they are outside git; a finding without a file at the folder of
    its module, else at `modhouse.yaml`, line 1;
  - severities `error` → `major`, `warning` → `minor`, `info` → `info`; the fingerprint
    has code, file, line and text: two equal findings of one file stay two;
  - written on a failure too; a report that cannot be written is an error of the run;
  - accepted when the reports of a failing `modhouse check` on `examples/shop` have the
    fields GitLab documents and name the same findings as the JSON document.
- **M6. `examples/starter`: the project to start from** (decided 2026-11-23, revised
  2026-11-25 after five reviews). `examples/shop` stays the demo of what ModHouse does (a
  cluster, every kind of object) and the fixture of the CI; what was missing is the
  smallest project laid out as recommended, which a user copies. It lives in this
  repository, so a change of a format updates it in the same commit and `ci-commit`
  proves it; neither a repository of a skeleton nor one of a demo now (before the
  release there is nothing to install, between releases it would go stale, the demo
  would copy `examples/shop`).
  - Two modules by domain (`events` core, `analytics` mart with a prefix), layers by
    `layers` and `layer:`, a contract, a scenario, a migration with Down; one server; the
    configuration from the environment (`MODHOUSE_DSN`, `test_environment`, the HTTP
    endpoint of the scenarios), the local values in `.env`; the CI of a pull request for
    GitHub and GitLab with the `jq` files of M5.
  - **The walkthrough of its README is run as it is:** `TestExampleStarter` runs the bash
    block after `<!-- e2e -->` in a git repository holding a copy (on every single-server
    environment of the matrix and on the ClickHouse of its compose in `project:
    examples`); `go test .` parses its CI files, which no CI here runs.
  - The quick start of the README keeps the picture of a project and points to it;
    TESTING.md points to its CI files instead of copies.
  - Moved to stage 10: an image `FROM` the ModHouse image with the modules copied in, as
    an init container; publishing the starter as a template repository or `modhouse
    init` instead, decided there. Dropped: the tests of an application (Behat) in the
    example (they test the application), a second compose file.
  - **The starter found three defects, each fixed with a test:** `schema refresh --module
    M` failed when another module depends on M (the objects of the dependent module,
    not installed by the replay, were reported as created by nothing); `lint` and
    `check` with a base ref without modules (the pull request that adds the first ones)
    failed with "no modules found" (now an empty project); `schema refresh` panicked on a
    `schema.lock` older than the files when an MV of it fired on a table no file creates
    any more (the graph of the lock leaves such a table out).
  - **Stage M6 done 2026-11-25** (72c150c, 68665c1): `ci-full` green on all 16
    environments at the first run; the review kept the comments of `.env` out of
    `GITHUB_ENV` in the GitHub workflow of the starter.

- **M6a. A history of migrations in `examples/shop`** (decided 2026-11-25 after two
  reviews). The templates of the migration playbook were run by hand once (stage 8) and
  by nothing since; now each is a migration of the shop, and the playbook shows the file.
  - Twelve migrations: a backfill (`MATERIALIZE COLUMN`, with a test of the migration),
    a skip index, a view created and dropped, a column renamed, `raw_orders` recreated
    with another `ORDER BY` (the stream paused, a copy, `EXCHANGE TABLES`, the old table
    dropped, the stream resumed), a Kafka table recreated, the schedule of an RMV, a
    dictionary. Every one has Down: the drop is of a view (a table's Down could not
    bring its rows back, and the playbook keeps saying so), the drop of the old table
    gets a Down that copies the rows back before the exchange of its Down.
  - **A merged migration runs again:** `check` runs the migrations of a pull request
    only, a fresh install records them; `TestExampleShopHistory` rolls the whole history
    back to the first migration, installs it again and compares with a fresh install,
    in `project: examples` only (on the clusters of the matrix it would add about 50
    tasks of `ON CLUSTER` a run, and a long queue fails 25.x, M3). A test of a migration
    still runs only on the pull request that adds it (`--all-migration-tests`: v0.2).
  - **The playbook shows the files:** a block under `<!-- examples/shop/… -->` is that
    file, checked by `go test .`; the playbook uses the names of the shop. Server facts
    (SERVER_FACTS, addendum of 2026-11-25): `ATTACH TABLE IF NOT EXISTS` of a table that
    never existed is refused (code 390), so a migration that pauses a stream fails where
    the stream was skipped (`--skip-tag external`; written in the playbook and the README
    of the shop); a stream off for long is a dropped MV, not `DETACH … PERMANENTLY`
    (`schema/` cannot model an object `system.tables` does not list).
  - **It found a defect, fixed with a test:** `rollback` without `--to` after a bootstrap
    took the first of the migrations recorded at one time, an older one under a newer
    applied one; now the highest version.
  - **Stage M6a done 2026-11-25** (a6aa75d, 098a6c4): `ci-full` green on all 16
    environments at the first run; `project: examples` 75 s (212 s in `ci-commit`, where
    the twelve migrations were new to the base and `check` rolled each down and up).

### v0.1 Replicated databases (before the v0.1.0 release)

- **M7. Databases with engine `Replicated`** (decided 2026-11-23, moved from Later;
  revised 2026-11-25 after a probe, SERVER_FACTS "A Replicated database on two shards").
  No project of the first user has one; the open schema of GitLab, whose HA mode is a
  `Replicated` database, is the example (CORPUS.md).
  - **`topology.mode: replicated`, files written for it.** No `ON CLUSTER` (the database
    refuses it; rule `on_cluster` reports every one there), `Replicated*` engines
    without Keeper arguments (preflight refuses arguments while the server does).
    Rejected: files with `ON CLUSTER` run with `ignore_on_cluster_for_replicated_database`
    (a floor of 26.1, a setting in the code; GitLab writes none). A team that wants one
    set of files for both modes sets that setting in `topology.settings` and turns the
    rule off. The mode is explicit, preflight checks it against the engine of the
    database both ways (`validate` runs without a server).
  - **One journal for all shards:** the state tables keep their explicit Keeper path,
    with `database_replicated_allow_replicated_engine_arguments = 1` for their DDL only;
    the quorum of their writes is a majority of the replicas.
  - **An inactive replica is not waited for:** `distributed_ddl_output_mode =
    'throw_only_active'`; unfinished DDL is an active replica behind the log of the
    database (`system.clusters`), `ddl_pending` after `lock.timeout`; an inactive one is
    the warning `replica_inactive` and catches up in the order of the log; reads of
    every replica skip an unreachable one (`skip_unavailable_shards`).
  - **Every object on every replica:** no placement (`replicas: one` / `one_per_shard`
    refused); a replace-mode RMV refused by preflight on more than one shard (its rows
    are lost: two `EXCHANGE`s per slot through the log); an RMV refused when Keeper
    lacks `create_if_not_exists` (25.x); tables of an engine that does not replicate
    are the warning `engine_not_replicated` (`system.table_engines`).
  - **Scratch databases of the same engine**, the Keeper path next to the database's.
  - Two environments: 26.10 replicated in `commit`, 26.3 and 26.10 in `full`, on the 2 ×
    2 compose; their suites are `TestReplicated…` (the cycle from different shards,
    concurrent installs, the refusals) and the fault test `TestReplicaDown`; GitLab in
    the corpus on 26.3 replicated (26.8+ refuses the schema itself).
  - Not covered: streams (Kafka) in a `Replicated` database (no consumer, no schema of
    the corpus has one).
  - **Stage M7 done 2026-11-25** (42831a7, 54e819f): `ci-full` green on all 19
    environments at the first run; the replicated environments 110 s each, GitLab in the
    corpus 279 s. Found on the way: an install with a replica down failed on the reads
    of every replica (`clusterAllReplicas`), now skipping an unreachable one in this
    mode (`TestReplicaDown`).

### v0.1 final passes — hardening and refactoring (before the v0.1.0 release)

Added 2026-11-23. They run after every functional change of v0.1 (M0, M0a, M0b, M1, T, M2–M7), in this order:
the hardening adds the tests that then guard the refactoring. A new feature found to be
needed goes before them, or into v0.2.

- **H16. Hardening of what M0–M7 added.** Defects are fixed here; nothing new is added.
  - **Faults:** the connection cut, the server restarted, `SIGTERM` and the lock lost at
    each step of `install`, `install --to`, `adopt`, `rollback` and `reapply`,
    on a cluster. After each: one valid JSON document, the requested reports, the right
    exit code, steps that agree with the journal, a re-run that completes the work.
  - **The contract:** every command crossed with every outcome (success, findings, bad
    usage, bad config, unavailable server, SQL failure) and every format; stdout and
    stderr parse; a golden test pins the JSON format and the error codes.
  - **Secrets:** a marker value in variables and the DSN appears in no output, log, JSON
    document, report or journal event, on every failure path.
  - **The rules against real schemas:** the corpus and `examples/shop`; every new finding
    is a true one or a fixed false positive. The adoption rehearsal is not part of the
    acceptance (decided 2026-11-26): its schema is outside this repository and runs by
    hand; stage 10 makes it reproducible. New server facts of M0
    (error modes, TTL, verbs with `ON CLUSTER`) are tested on the matrix and listed in
    SERVER_FACTS and GUESSES.
  - **The matrix:** versions, topologies and the server configs `odd` and `eager`;
    repeated runs of the new fault tests to find flaky ones. The rehearsal of a takeover
    with a partly applied history on the release candidate moved to stage 10 (decided
    2026-11-26): it needs the release candidate.
  - Accepted when no known defect of M0–M7 is left open or unlisted; ci-local green.
  - **Done 2026-11-26** (commits `5370317` … the review):
    - Faults (`TestFaults`, suite `fault`): the release of the lock bounded and retried
      (it hung past the grace period of a pod with Keeper paused), the warning
      `lock_release_failed`; a run that lost the lock writes no journal event (it wrote
      `failed` over the event of the run that took the lock over, which then ran the
      migration again); 394, 999 and 279 in a statement are `outcome_unknown`; 279 / 999
      outside a statement `database_unavailable`; a write of the journal bounded (30 s);
      a second signal ends the process.
    - The assumptions about the server: `replicated` on 25.5 in group `full` (the
      refreshable view needs the Keeper flag there); GUESSES K14–K19.
    - The contract (`TestCommands`, `TestDocumentShape` and `document.golden`): no
      empty `hint` in the record of the error.
    - Secrets (`TestSecrets`): a DSN that is no URL is `config_invalid` (was
      `unexpected`).
    - The rules on the corpus (step 9 of `TestCorpus`, CORPUS.md): one false positive
      fixed (`aggregate_target`, `picks_rows`).
    - SERVER_FACTS by topic with the source merged in; stands in CONFIGURATION.
    - Repeated runs: `TestFaults` three times (36 of 36), the contract and secrets tests
      three times, green.
    - Listed, not fixed: the default `lock.ttl` of 1h (a crashed run blocks the next
      deploys of the database for up to an hour unless `modhouse unlock`); `adopt` has
      no fault test; a signal before the handler is installed leaves no document; a
      journal write cut at 30 s may still land, after which the `unknown` event written
      next wins (the migration stays pending).
  - **After H16, 2026-11-26** (commits `87d588d` … the config): `lock.ttl` 2m by default
    (was 1h: a run that died blocked the deploys of its database for an hour);
    `failed_meanwhile` (a run that waited for the lock of a failed run runs nothing, a
    waiting rollback takes no version before a failed Down); stands on one cluster (the
    queue of distributed DDL is shared with the default `distributed_ddl.pool_size` of
    1, probed; the lock is per database); `exposes` instead of the `public` of
    module.yaml, the cases of `module_dependencies` named `dependencies/<object>`. The
    config simplified: no `unlock` (SQL in the playbook), no `dump.replace`, a `dsn`
    with an optional `password` instead of six keys, one `connection.settings`,
    `policies` with `match.folder` instead of `groups`, `state: {engine,
    insert_quorum}` without the names of the state tables. Lost on purpose: the
    placeholders of `dump.replace` (written by hand once in a takeover), settings for
    DDL only, renamed state tables.
- **RF0. Gates of maintainability** (decided 2026-11-26 after a review of the code by
  package and size; the first block of RF, not a stage of its own). An agent writes
  most of the code: the gates catch what it leaves behind, and tell RF where to look.
  - **Done 2026-11-26** (commits `a26e060` … the docs):
    - `go run ./internal/ci deadcode` (`go tool deadcode -test` with every build tag of
      the tests) in `make lint` and the lint job: a function nothing calls, not even a
      test, fails. It found `engine.WithStateTables`, left over by the config of H16.
    - `gocognit` 20 (was the default 30); the 32 functions above it are the baseline
      listed by path and name in the exclusions of `.golangci.yml`.
    - Fuzz tests of code without a server, the job `fuzz` of the group full (each 30 s,
      one worker, no minimization): the lexer (every token is the source at its offsets), the sections
      of a migration (no statement of Up past a down marker), the scan of references,
      `Redactor` (no registered value in its output, redacting twice changes nothing),
      `config.Parse`, the password of a DSN. Found at once: a DSN `url.Parse` refuses
      gave the password in its error (`clickhouse://u:pass/word@h` reads `pass/word`
      as a port); fixed, every such error is one message now.
    - GUESSES K20: the closed list of `picks_rows` (H16 added it unlisted).
    - A run of mutations (Gremlins v0.5.0, `gremlins unleash ./internal/<package>`, its
      default mutators; not a gate): of the mutants the tests reach, killed in `rules`
      92%, `envsub` 91%, `graph` 82%, `config` 82%, `sqlfile` 81%. 168 lived; 38 of them
      invert a condition, the rest move a boundary or an arithmetic step, often to the
      same behaviour. RF reviews the inverted conditions first: `config/options.go`
      (the mode of the topology, `connection.settings` merged into the DSN), `rules`
      (`model.go`, `layers.go`, `ownership.go`, `rules.go`), `sqlfile` (`history.go`,
      `refs.go`, `ddl.go`, `quote.go`).
    - Not taken: thresholds of coverage and diff coverage (unit coverage understates
      `engine`, `state` and `server`, tested against ClickHouse); dashboards and the
      history of metrics; a limit on the size of a file; a hotspot analysis (the size of
      the packages and the baseline give the order); the architecture rules "SQL only
      through `runner`" (`state`, `ddl` and `modtest` run SQL by design) and "only
      `state` writes the state tables" (already so). `govulncheck`: stage 10.
- **RF. Refactoring and maintainability** (as the code review of 2026-11-12 and the
  maintainability pass of 2026-11-13). No change of behaviour: the tests, golden files
  and JSON contract stay as they are.
  - A review by area (duplication, Go idioms, dead code, readability), every finding
    checked in the code; a bug it finds is fixed in a commit of its own.
  - Dead code by `deadcode` with the integration and corpus tags; the dependency layers
    reviewed (`architecture_test.go`); `make cover`, tests for branches that guard
    behaviour.
  - **Measure:** fewer lines and no helper with one caller. An abstraction that does not
    pay for itself is not added (the review of 2026-11-12 grew the code).
  - **Docs against the code:** every command, flag, config key, rule, error code and
    state column in spec/ and guides/ exists in the code and the other way round; marks
    of releases current; the public-repository deny-list check run again.
  - **From RF0** (2026-11-26):
    - Each function of the `gocognit` baseline: simplified and removed from the list,
      or kept there with its reason; never split into helpers of one caller to pass.
    - The four largest files: `check/consistency.go`, `ddl/probe.go`,
      `engine/errors.go`, `sqlfile/refs.go`.
    - Functions only tests call (`deadcode` without `-test`): `WithAppliedBy`,
      `SingleNode`, `Cluster`, `cli.WithOutput`, `ddl.Graph.Fires`, `Marked.Place`,
      `envsub.MapLookup`, `errcode.Codes` / `WarningCodes`, `sqlfile.Writes`: deleted,
      or kept for a reason (a test of completeness).
    - GUESSES.md against the code, in the step "docs against the code": the paths of
      its rows exist (`ddl/deps.go`, `ddl/normalise.go` and `goose/goose.go` do not),
      every closed list or heuristic added since H14 is a row.
    - Questions, answered in the review: a rule is registered in two lists (`All`,
      `defaultLevels`); which pure decisions of `engine` are tested only against
      ClickHouse (recorded; not moved out for a test alone).
    - The mutants that lived in the run of RF0.
  - **Progress 2026-11-26** (commits `5bc3c05` … the docs):
    - Functions only tests call: moved to `export_test.go` (`cli.WithOutput`,
      `engine.WithAppliedBy`, `SingleNode`, `Cluster`, `ddl.Graph.Fires`,
      `Marked.Place`) or deleted (`sqlfile.Writes`, `ci.envList`); kept with the reason
      in their comment: `envsub.MapLookup`, `errcode.Codes` / `WarningCodes`.
    - The `gocognit` baseline: `InstallScratch` and `proveGraph` simplified below 20,
      three others simpler; 30 kept, each with its reason in `.golangci.yml`.
    - Mutants: tests for the mode of the topology, `connection.settings` merged into
      the DSN (a branch the driver never takes deleted), `one_per_shard` in replicated
      mode, `{engine}` in `roles.stream` only, a dependency on a module without
      `exposes`, a module of migrations only in the golden case `layers`, dictionaries
      renamed and exchanged in the history; each checked against its mutant.
    - The questions: the two lists of the rules stay (`TestBuiltinNamesUnique` checks
      that every default level names a rule; a new rule is one or two lines of one
      file); the pure decisions of `engine` (the plan, `meanwhile`) stay tested against
      ClickHouse, not moved out for a unit test.
    - The four largest files: many small functions each (the largest is in the
      baseline); split into files they lose no line, kept.
    - Docs against the code: the flags of every command (CLI.md), the keys of the
      config (CONFIG.md, both ways), the rules, the columns of the state tables and the
      codes (TestErrorCodes) match; "layer dependencies" of `modhouse test` renamed
      "module dependencies" in seven documents; GUESSES K1 and K10 point at the code
      of today.
    - The review by area of the code since the last one (2026-11-13; most of
      `engine`, `cli`, `check`, `config`, `rules`, `modtest` was written or moved
      since): `dupl` at a third of its threshold finds two pairs, merged; the names of
      the state tables, fixed since H16, are no longer an option of `Engine` nor a
      parameter of `engine.Diff`; no exported type, constant or variable is unused;
      the CLI stays thin (flags, one call of `engine`). Only a finding that removes
      lines or duplication was changed.
    - The rest of the inverted conditions: tested (the layer of a source and a sink,
      the engine of a schema object from the lock, hex escapes, a quoted call of a
      parameterised view, `ALTER … ON CLUSTER` in the history, …) or equivalent
      (`headerDone`, the quoted alias of `refs.go`, `keep.go`, two of `config`). The
      mutants that move a boundary are not reviewed: most keep the behaviour.
    - `make cover`: 86% of the statements by every test on 26.8 single and cluster.
      Uncovered in `engine` and `state`: the code of the replicated topology (its own
      environments test it) and the refusals no test reaches, now pinned by
      `TestRefusals` (the code of each in the JSON contract) and `TestDumpWrite` (a
      partial dump merged into the existing schema.lock).
    - The adoption rehearsal moved to stage 10, as decided for H16: its schema is outside
      this repository, stage 10 makes it reproducible.
    - Checked the tracked files, commit messages and Git history for private references.
    - ci-full found the fuzz job failing with "context deadline exceeded" and no input,
      also alone on an idle machine: the fuzzer minimizes every new interesting input
      for up to a minute, and a run of 30 s that ends in one fails (no input of the
      corpus is slow: 96 µs at most). Minimization is off (`-fuzzminimizetime 0`): six
      runs of `FuzzScanRefs` in six pass at ~1.45 million executions, against 9 to 28
      thousand before; a failing input is still written, as found. Tolerating a failure
      without an input was considered and not taken: a target that hangs fails so too.
    - Done 2026-11-27: ci-full green but for the fuzz job (fixed as above, then run
      alone); two environments failed once under a load of 14 — Keeper paused at the
      end of a migration's TTL, a server of the replicated corpus resetting its
      connections — and passed alone on an idle machine. The fuzz job under the load of
      the clusters is next checked by the ci-full that ends CF.
  - Each step is a commit after a green ci-local; ci-full green at the end (the adoption rehearsal: stage 10).

- **26.11: the arguments of parameterised views hidden (2026-12-04).** Nightly on head
  failed: 26.11 shows `pv(n = 10)` as `pv(n = '[HIDDEN]')`, with no setting of its own to
  turn it off (SERVER_FACTS, "Arguments of parameterised views hidden"), so the reads probe of
  `schema refresh` failed on an MV over a parameterised view. Done: the parameters come
  from `system.tables.parameterized_view_parameters` (not the text of the view, which
  hides a parameter a view passes on); the probe gives a hidden argument the default
  value of its type and skips a view whose `SELECT` fails with it; the lock writes every
  argument of a parameterised view hidden on every release (the value lives in the
  schema file, and an entry no longer depends on the release that wrote it, nor goes
  stale when an argument changes); `hidden_secret` names the argument; 26.11 in Nightly with a
  cross-version set of its own (25.5, 26.10, 26.11). From the review of the pull request:
  an object that calls a parameterised view is unchanged only if no migration touched it
  (a migration changing an argument kept the old file: refresh failed on 26.10, kept a
  stale file on 26.11); an object dumped from a server that hides an argument is refused
  (`ALTER … MODIFY QUERY`: the file would pass `'[HIDDEN]'`); a skipped reads probe is
  the warning `probe_reads_skipped`. From the second review (decided 2026-12-04): a
  value the server hides is left out of every comparison, as a password, with no
  comparison of the statements that defined the object (a branch that compared them was
  set aside); canonical DDL hides the arguments on every release, so every comparison
  is the same on every release and the main matrix tests the path of 26.11 (on 25.5 to
  26.10 `diff`, `check consistency` and the proof of `schema refresh` no longer see a
  changed argument; warnings that list such objects were set aside: they would show on
  every run); generation keeps what is known: a file dumped with a hidden argument is
  refused also with no statement to name (a `String` parameter takes `'[HIDDEN]'`),
  a dumped `'[HIDDEN]'` is refused by rule `hidden_secret`; the reads probe skips a view only when
  the server refuses its `SELECT`, not on a lost connection, a timeout or a done
  context. Left:
  - probe the parameterised views themselves with default values (they are skipped, as
    before);
  - a call of a parameterised view of another database keeps its arguments in the lock:
    a lock written on 26.10 does not match 26.11 there;
  - `adopt.previous` checks the lock after the migrations it runs: whether a check that
    cannot succeed is known before them, and whether a re-run continues from the journal
    (from the review of the Nightly failures; to reproduce in a test first);
  - 26.11 as the latest main release, 26.10 to Nightly (CONTRIBUTING.md, "Supported
    ClickHouse versions"): a change of the matrix of its own.
  - when every supported release is 26.11 or later (the oldest leaves by the policy of
    CONTRIBUTING.md, "Supported ClickHouse versions"), the server hides the arguments
    itself: the hiding in canonical DDL (`ddl.HideViewArgs`, most of `viewArgs`) can go,
    with the cases of `TestHideViewArgs` that only a release before 26.11 needs. Nothing
    else the server tells shortens it now: `formatQuery` hides no secret on any release,
    and `EXPLAIN AST` shows the calls but not where they are in the text.

### v0.1 configuration of objects (before the v0.1.0 release)

Decided 2026-11-27 after several iterations of review: what ModHouse knows of an object
besides its DDL came from five places with four kinds of selectors — `policies` of
`modhouse.yaml` (kind, engine, folder → tags, `allow`, `replicas`), `layer` of
`module.yaml`, `layers.prefixes`, `layers.external`, `graph.opaque` — with `external`
meaning three things; a folder of `match.folder` selected in every module at once, and
one object could not be exempted from a rule. Fewer keys is better: the place of a file
says what it is, as the layout of `tests/` does.

- **CF** — one place per question:
  - `modhouse.yaml`: the database and the policy of the project (connection, topology,
    which rules apply, layers, naming); it names no object and no module. Removed:
    `policies`, `graph.opaque`, the parameter `external` of `unread_objects`;
    `layers.external` renamed `layers.other_databases`.
  - `module.yaml`: the boundary of a module and what is special about its objects.
    Removed: `layer`. New: `objects` — per name or pattern, `allow` (rule → reason),
    `replicas`, `opaque`; checked by the project error `module_objects` (an unknown
    rule or a project error, a rule without a reason, a placement the topology cannot
    have or two placements of one object) and by rule `module_visibility` (an entry
    matching no object of the module, an opaque one matching an object of another);
    `lint` notes every allowed rule per module.
  - Folders of `schema/`: the name of a folder is a tag of what is below it; a folder
    named like a layer gives its layer. Built in, as before: an RMV on one replica
    without `ON CLUSTER`, the tag `external` of the tables of the streaming engines.
  - The layer of an object: its role or the target of its view, else its hint (the layer
    prefix of its name, else its folder), else none; a hint that says another layer — a
    prefix and a folder that disagree, a view whose prefix or folder is not the layer
    of its target (silently ignored before) — and a layer folder inside another are
    violations of `layer_order`.
  - Migrations do not know folders: `schema refresh` keeps the file of a changed object
    where it is, writes a renamed one next to its old file and a new one at the root of
    `schema/`, where it takes the layer of its prefix or gets one when it is moved.
  - Considered and not taken (DESIGN, "Who says what"): `default_layer` in place of
    `layer`; policies also in `module.yaml`; `match.module` or exceptions by name in
    `modhouse.yaml`; widening the tag `external` to the integration engines (a `File`
    table is no outside system; a folder `external/` tags such tables).
  - Done when: no key of `modhouse.yaml` names an object; every behaviour a policy gave
    is tested through `objects` or a folder; the contradictions of hints fail with
    their reason; the examples and the golden case of layers in layer folders, their
    findings unchanged; ci-local green.
  - **Done 2026-11-27:** `project.EffectOf` (built-in defaults, folders, `objects`)
    replaces `Selector` / `Policy` / `Apply`, `WithPolicies` and the replicated
    transform of the policies; opaque objects are looked up by name in `objects` of every
    module, so an object a migration created, without a schema file yet, is found too;
    rules `TestLayerHints`,
    `TestModuleObjects`, `TestObjectExemption`, `TestEffectOf`; the golden case of
    layers in `core/`, `raw/`, `sources/`, `export/`, `mart/` with the same findings.
    A change of the format of `module.yaml`: a revision with `layer` no longer loads,
    so `check --base-ref` of the examples was run against the tree of the commit
    (`MODHOUSE_EXAMPLES_BASE_REF`), not the old one; no compatibility, nothing is
    deployed. ci-full green (the corpus, replicated and cross-version environments of
    the first run, the rest rerun after a fixture of `TestPublicContract` kept
    `layer: mart`; the fuzz job without minimization green under the load of the
    clusters).
  - **Shorter, 2026-11-27 (a review after CF):** one lookup of opaque objects
    (`Project.OpaqueOf`, any module) instead of three; the unused `Effect.Opaque`
    dropped; the keys of an entry checked by decoding; one list of the streaming
    engines (`project.StreamingEngines`). And a fix: an entry matching no object was a
    project error, so a stale entry — of an object a migration dropped, or renamed
    before `schema refresh` wrote its new file — stopped `install` and `schema refresh`;
    it is a violation of `module_visibility` now (as an `exposes` name of no object),
    with an opaque entry matching an object of another module.

### v0.1 streams in the example (before the v0.1.0 release)

Decided 2026-11-27 after several iterations of review: `examples/shop` read Kafka into
typed columns and skipped up to 10 broken messages a block (`kafka_skip_broken_messages`),
which drops them; its raw table was a typed fact table with the history of `ALTER`s. An
example is what projects copy.

- **EX** — the example a project can copy, losing no message:
  - Rule `stream_errors`: a number of broken messages to skip is a violation of its own,
    no longer handling (reverses the M0 decision "a set `*_skip_broken_messages` counts
    as handling": those messages are dropped and kept nowhere; a stream that may lose
    them is allowed in `objects` of its module); the advice is `coalesce(_error, '') =
    ''`: `_error` of FileLog is `NULL` for a good message, so `_error = ''` dropped every
    good one (SERVER_FACTS.md, "Errors of a stream and JSONAsString").
  - The e2e tests of the examples move to `examples/`; the suite e2e runs them in every
    environment as before.
  - Orders: a Kafka table of one `json_message String` (`JSONAsString`, error mode
    `stream`); raw keeps every message as it came with the verdict of parsing; a typed
    `orders` in core; a view of the rejected; the history rewritten.
  - Payments: deduplication by an `APPEND` RMV on one replica, a window of reading and a
    window of checking, every assumption in its comments and tested at each boundary.
  - **Done 2026-11-27.** Found on the way: the advice `_error = ''` dropped every good
    message of FileLog (`NULL`); `JSONAsString` matches braces only (`{"c": }` is good,
    so the parse checks `isValidJSON`); 25.5 refuses a comment between the rows of
    `VALUES`; an MV reads the `MATERIALIZED` columns of its source, so the table parses
    a message whoever inserts it and a scenario tests the parse without a broker;
    `REFRESH` of a stopped RMV does nothing; `payments`, read only by the RMV that
    deduplicates it, is allowed `unread_objects` in `objects`; the refreshable views of
    the example read local tables, so the example assumes one shard (written in their
    comments). Open: whether `schema.lock` should keep a read of an RMV's own target
    (now merged into `to`), and the `DEFINER` of an RMV (removed from `schema/`).
  - **The query of a view re-created under a paused stream (2026-12-03).** The example
    changes the query of `reports__mv_daily_revenue` by `DROP … SYNC` and `CREATE` with
    the stream of module shop detached around them, not by `MODIFY QUERY` (still
    documented as the other way, neither preferred). A module can pause only in its own
    migration (`install` applies the migrations module by module), so
    `no_foreign_writes` takes a `DETACH` of a view over a stream of another module and
    its `ATTACH` later in the same section for a pause, not a change. **Deferred:** a
    rule that refuses a view re-created without a pause of what fills its source (a
    `DROP` and a `CREATE` into the same target in one migration; the streams above the
    source by `schema.lock`). Found while designing it: a `Distributed` table in the
    chain keeps sending after the pause (`SYSTEM FLUSH DISTRIBUTED`), a `Buffer` table
    flushes later and async inserts land later; an RMV writing into the chain (does
    `DETACH` wait for its refresh?); a new source of the view is a backfill, not a gap;
    the advice must place the statements as the view is placed (`ON CLUSTER` or one
    replica); a misspelt view in `DETACH IF EXISTS` pauses nothing and no rule sees it;
    a `DROP` and a `CREATE` in two migrations; `DETACH … PERMANENTLY` against a restart
    of the server during the pause (unchecked).

### v0.1 lock on a single server (before the v0.1.0 release)

Decided 2026-11-28: the landing page promises protection against concurrent deploys, and a
single server has none (`lock.enabled: auto` is off for `single`).

- **LK. A lock without Keeper on a single server.**
  - **Facts (26.8, probed 2026-11-28):** without Keeper `KeeperMap` cannot be created at
    all (`KeeperMap is disabled because 'keeper_map_path_prefix' config is not defined`);
    a single server has no Keeper in its default configuration. `CREATE TABLE` without
    `IF NOT EXISTS` is atomic on one server: 20 rounds of 8 concurrent creates, exactly
    one winner in each, the others `TABLE_ALREADY_EXISTS`.
  - **Direction, decided after the probes below:** a lock by DDL with generations. The
    lock is a table `…_g<N>`; taking it is creating the next generation, which only one
    run can do; a takeover of a lock without heartbeat for `ttl` creates `g<N+1>`; a
    holder that was only slow sees a newer generation at its heartbeat and stops before
    its next statement; a release drops its table. One table without
    generations is rejected: a drop by name is unconditional, so a slow taker could drop
    the fresh lock of another run.
  - **Cluster and `replicated` stay on `KeeperMap`,** one mechanism per topology, no
    detection. Reasoning to confirm by a probe: a table created on the connected node
    only does not exclude a run that a balancer sends to another node; `ON CLUSTER`
    gives one winner through the ordered queue but waits for every host, so one host
    down would block every deploy (M7 waits for active replicas only).
  - **Rejected:** requiring Keeper on a single server (a demand on the user); a lock row
    in an ordinary table (an insert and a check are not atomic).
  - **Probes first:** a takeover after `ttl`, the visibility of `CREATE` and `DROP`
    between connections, a restart of the server while a lock is held; on a cluster,
    the two cases above.
  - Accepted when two concurrent `install` on a single server run one at a time, a run
    that died is taken over after `ttl`, `lock.enabled: auto` is on for `single`, the
    fault tests cover it; spec STATE_TABLES and CONFIG updated; ci-commit green.
  - **Outcome** (2026-11-28): the probes confirmed the direction. On 25.5 and 26.10: one
    winner of a `CREATE TABLE` in 20 rounds of 8; a table and its comment visible to
    another connection at once, gone after `DROP`; the tables, comments and rows survive
    a restart. On the 26.8 cluster: a table created on one node does not stop a create on
    the other; `ON CLUSTER` with a host down answers the winner `TIMEOUT_EXCEEDED`. Done:
    - the lock of a single server is the generations `modhouse_lock_g<N>`: the owner in
      the comment of the table, heartbeats and the release as rows; the newest is the
      lock; its winner drops the older ones; the newest is never dropped, so a run that
      read the generations long ago finds the newer one and gives up;
    - the waiting, the heartbeat, `CheckLock` and the release are shared by both
      mechanisms (`internal/state/lock.go`, `lock_keeper.go`, `lock_generations.go`);
    - `lock.enabled` is `true` (default) or `false`: `auto` is gone, as the lock is on in
      every topology;
    - preflight checks `CREATE TABLE`, `DROP TABLE`, `SELECT`, `INSERT` on the database
      for the lock of a single server; rule `unique_object_names` refuses an object
      named like a generation; dump and diff skip the generations;
    - tests: `TestStaleLockRace` and the lock tests of the engine (`TestConcurrentInstall`,
      `TestLockTimeout`, `TestStaleLockTakeover`) run on a single server too,
      `TestGenerationLock` is new; the suite fault runs on a single server (the faults of
      the lock; those of Keeper and replicas skip), with the new case "server restarted
      while the lock is held";
    - spec STATE_TABLES ("Single server"), CONFIG, CLI, DESIGN, the guides, the playbook
      (the release by hand), GUESSES K21.

### v0.1 contracts of consumers (before the v0.1.0 release)

Decided 2026-11-28: a contract is the part of the schema a reader relies on, so its source
is the reader, not the owner of the schema (dependency inversion: the owner does not guess
what consumers need; both depend on the contract the consumer declares).

- **CT. Contracts written by consumers.**
  - **ModHouse reads only the tree of the repository;** the consumer does nothing
    either. Bringing a consumer's files into the repository is the job of the project's
    CI, by any means (a git submodule, a subtree, an artifact, a pull request of a bot);
    ModHouse does not depend on the means.
  - **The strongest contract is the consumer's real query:** its `SELECT` in a
    contract's `.sql`, checked by `DESCRIBE (query)` (it compiles; its columns and types
    are those of the CSV). A spec of the consumer (OpenAPI, JSON Schema, Avro) is weaker:
    it does not know the types of ClickHouse, and a contract compares the type exactly.
  - **In ModHouse:** contracts of a consumer in a subfolder of `tests/contracts/` (one
    level); a contract named by its file, not by one object (a query reads several);
    `public_tested` counts the objects the query actually reads, as the server reports
    them (the probes of reads), never by parsing its text.
  - **The example (`examples/shop`):** an application `billing` with its own query, as a
    folder that stands for another repository; the e2e test makes a git repository of it
    in a temporary directory, adds it as a submodule to a copy of the project, runs
    `modhouse test` (the contract checks the query) and runs the same file on the
    installed database, as the application does. The submodule is one way of the
    example, not a requirement.
  - **Decided 2026-11-28** (after three review iterations; probes on 26.8: a `DESCRIBE`
    of a query with an unset `{id:UInt64}` fails with code 456, any value gives its
    columns; `query_log.tables` of a query of a view lists the view and the tables under
    it; the loader of the tests does not enter a symlinked folder):
    - **The folder of a consumer:** `tests/contracts/<consumer>/<name>.sql`, the query
      as the application runs it, with an optional `<name>.csv` (`name,type`: the
      columns and types the application expects; without it the query only has to
      compile) and an optional `<name>.params`. Only these files, one level; the case is
      `contract/<consumer>/<name>`. The contracts by object (`tests/contracts/<object>.csv`
      at the top) stay as they are. A consumer keeps its queries as files in a folder of
      its own repository (a query built in code is moved to a file: the contract checks
      the file the application runs).
    - **Bringing it in (the means of the project):** for example a git submodule
      anywhere in the repository and `tests/contracts/<consumer>` a symlink to its
      folder of queries. The CLI reads `modules_dir` through `os.Root` at the
      repository (the nearest folder above it with `.git`, `modules_dir` itself without
      one), so a symlink is followed only inside it (the root of the `fs.FS` is
      `modules_dir`, which a submodule at the top of the repository is outside of:
      found in the implementation); a symlink to nothing ("a submodule not checked
      out?") or out of the repository is reported, never skipped: a contract silently
      gone is a test lost. The base revision (`git archive`) has neither symlinks nor
      submodules: the contracts of consumers run on the head only.
    - **Parameters:** the lexer finds each `{name:Type}` of the query and ModHouse
      passes the default value of the type, as the server gives it; `<name>.params`
      (`name,value`) overrides them, for the cases where the value changes the type of a
      column (`toDecimal64(x, {s:UInt8})`, a tuple index) and for `Identifier`, which
      has no default (refused without a value, with the advice).
    - **`public_tested` moves to `modhouse check`** (as `public_contract`; as a static
      rule it checks nothing, `validate` notes it): an object of a public layer is
      tested when a contract names it (by object) or a consumer query reads it, as
      `system.query_log.tables` of its `DESCRIBE` says on the scratch database (the probe
      of reads of `schema refresh`, the analyzer pinned). Every logged object counts,
      also one read through a view: the server does not tell direct reads, and
      subtracting what another read object reaches would miss a table read both directly
      and through a view (GUESSES). Not in the lock: a bump of a consumer would make it
      stale.
    - **A consumer query reads its module and its dependencies:** in `modhouse check`
      an object of another module that is not in the transitive `depends_on` fails the
      contract with the advice to add the dependency (`exposes` is not checked: the
      server lists the tables under a view too, which the view may read legitimately); objects of other databases are
      the consumer's business. `check` installs the selection with its dependencies, so
      a contract never needs skipping.
    - `modhouse test` (also `--no-scenarios` before a deploy) runs the consumer queries
      as `DESCRIBE` on any database: the reads are taken only in `check`.
  - Accepted when the example's consumer query is brought in by the submodule, checked
    by its contract and run by the e2e; a broken query and a broken column fail the
    contract clearly; spec TESTS_FORMAT and CONFIG (`public_tested`) updated; ci-commit
    green.
  - **Outcome** (2026-11-28): `project.Consumer` (the folders of `tests/contracts/`,
    a symlink followed, a problem kept) filled by the loader and passed by the
    inventory; `sqlfile.QueryParams` (the lexer); `modtest` describes a consumer's query
    with its parameters (`defaultValueOfTypeName` of the server, `.params`, an
    `Identifier` refused without a value, an unused value refused); with `Suite.Reads`
    (`modhouse check`) each contract is described once more on one connection with a
    mark and the analyzer pinned, `ddl.QueryReads` reads `query_log.tables` back, a
    consumer query reading a module outside its dependencies fails, and
    `public_tested/<object>` cases are added; the static rule only notes it. The CLI
    reads `modules_dir` through `os.Root` at the repository; `check consistency` and the
    proof of refresh skip a symlinked folder. `examples/shop`: `consumers/billing`
    (two queries) linked into `reports`, `public_tested: error`;
    `TestExampleShopConsumer` adds billing as a real submodule, runs the query as the
    application does, breaks `reports__daily_revenue` (a renamed and a retyped column)
    and deinitialises the submodule. Found by the matrix (SERVER_FACTS, "The queries of
    consumers"): with the analyzer off `query_log` logs no table of a `DESCRIBE` and a
    query parameter as an argument of a parameterised view is refused; on 25.5 the native
    protocol refuses a parameter named like a setting (`{limit:…}`): the example reads
    the table and names its parameter `top`. GUESSES K22. ci-commit green; ci-full
    green.

### v0.1 documentation site (before the v0.1.0 release)

- **S. A page about ModHouse** (added 2026-11-24, revised 2026-11-28): documentation in
  HTML, with its sources in the repository of ModHouse. It runs after LK and CT, because
  it describes the final commands, formats and rules, and before stage 10.
  - **Decided 2026-11-28** (after review iterations; replaces the points of 2026-11-24
    marked *revised*):
    - **Positioning:** "SQL-first data model engineering for ClickHouse", subtitle "Write
      SQL migrations and tests. ModHouse handles the workflow". VISION, README and the
      description of the root command change in one commit, at the start of the stage;
      `examples/starter` turns on the checks of the data model (`aggregate_target`,
      `stream_errors`, `single_writer`, `unread_objects`, `public_documented`,
      `public_tested`) at level `error`, as `examples/shop` does; the defaults in the code
      stay (a takeover of an existing schema would be noisy).
    - **Generator: Zensical, its version pinned.** Probed against Hugo on files of the
      spec and the landing design: both render the landing as designed; Zensical takes a
      page's title from its `#` heading, rewrites links between `.md` files with anchors
      and warns about broken ones by itself, and gives the navigation, the table of
      contents and the phone layout; Hugo needs a theme of our own (about 300 lines) and
      a hook for links. Zensical is 0.1.x: the sources stay plain Markdown, so a move to
      Hugo would rewrite the templates only.
    - **Design:** the landing as the design of 2026-11-28,
      [design/landing.html](design/landing.html) (the owner's laid-out page, kept as the
      reference and not served: open it in a browser at three widths, its breakpoints are
      1200 and 700 px). The site reproduces its palette (the tokens of its `:root`), font
      stack, logo, header, hero, the four step cards with their arrows and the result
      bar; the pages of documentation take its palette, font and header. Light theme
      only; no search in the first version; no analytics; a 404 page and a favicon in the
      style. **Departures decided:** no tagline in the header (the hero carries it); the
      header links are Get started, Docs, GitHub (the design has Guide, Examples,
      GitHub); the text of the cards is checked against the spec (see Landing below), the
      owner simplified some of it for clarity, and any difference is discussed with the
      owner before it is changed. Accepted by screenshots of three widths set beside the
      design's.
    - **Reference checked against the code, not generated** (replaces "Generated from
      the code"): the text stays in the spec, one copy readable on GitHub and on the
      site; tests, as `errcodes_test.go` does for the codes of errors: the rules of
      `docs/spec/RULES.md` equal the registry with their default levels, the headings of
      commands of `CLI.md` equal the commands of cobra, the tested versions equal
      `server.Tested` (already equal to the matrix).
    - **The spec describes only what exists:** the plans of v0.2 in `docs/spec/` and
      `docs/guides/` (about 30 places, `init`, `doctor`, `affected` among them) move here
      word for word; "ModHouse does not do this, do it so" stays.
    - **Examples work:** every command on the landing runs in the job `examples` on
      `examples/shop`; code on the pages is included from the files of the examples
      (snippets), not copied; the CI files of `examples/starter` are shown as they are.
    - **Build:** a command of `internal/ci` builds the site and serves it locally; CI
      builds it on every pull request (broken links fail) and keeps the result as an
      artifact; published only at the release.
  - **Done 2026-11-28** (the mechanical part, in T mode): the positioning (README, VISION,
    the root command; `examples/starter` with the checks of the data model at `error`,
    its mart documented and with a contract); the plans of v0.2 moved out of the spec
    (v0.2 below); the reference checked against the code; the examples of rules and their
    test; the build of the site. Found on the way and decided:
    - **The reference tests** read today's homes of the text: the project errors and the
      levels of `CONFIG.md` "Rules" against the registry (`TestRulesReference`), the
      headings of `CLI.md` against cobra (`TestCommandsReference`), the table of
      CONTRIBUTING.md "Supported ClickHouse versions" against `server.Tested`
      (`TestTestedIsDocumented`; the line of DESIGN.md that still said 25.3 now points
      there). When the Rules page is written, the levels move into `RULES.md` and its
      test with them.
    - **`docs/spec/RULES.md`** exists as the skeleton of that page: a section per check
      (`TestRuleExamplesCover`: one per check of the registry, those without an example
      listed in the log), each with its example; what a check does stays in CONFIG.md
      and DESIGN.md until the page is written from its outline.
    - **The base of an example** is `base/`, else the project itself, not an empty
      commit: `schema refresh` from an empty base refuses a schema file no migration
      creates. **Its topology** is that of its `modhouse.yaml` (single by default), a
      condition of testscript (`[topology:NAME]`), instead of a line of the session: an
      example that installs on a single server would be refused by a `Replicated`
      database. Examples skip the servers configured unlike the defaults
      (`[default_config]`, `MODHOUSE_TEST_SERVER_CONFIG`): on `eager` `modhouse check`
      lists the settings of its profile that are not of tier Production, as it should.
    - **Examples not written** (39 of 44 are): `schema_lock_current`,
      `alter_of_templated_object` and `rename_of_view_source` need a `schema.lock`
      written before the change (an example holds none, and a refresh of the changed
      state fails or rewrites it); `dict_query_qualified` needs a dictionary that loads
      in the scratch install although its query names no database; `file_encoding`
      cannot be shown on a page in UTF-8. A way for the first four (commands that run on
      `base/` before its commit) is decided with the Rules page.
    - **Zensical 0.1.1** (the newest release older than two weeks), run by `uvx`
      (`go run ./internal/ci site`, `make site`, `SERVE=1`); `zensical.toml` at the root,
      `docs/` as its pages, `design/` excluded, light theme, no search. The anchors are
      GitHub's (`pymdownx.slugs.slugify`): with the default ones the links between the
      pages broke on the site. A relative link out of `docs/` is broken on the site and
      the build reports it only for a page, so such links are addresses on GitHub
      (`TestDocsLinksStayInside`). A txtar block renders as plain text. The build is
      `--strict`, part of `make ci-commit` / `ci-full` and the job `docs: site` (artifact
      `site`).
  - **Landing done 2026-11-28** (in T mode): the hero, the four steps and the result as
    the design, in `theme/` (the custom directory of Zensical): `home.html` the template
    of `docs/index.md`, `partials/header.html` and `logo.html` the header of every page
    (the logo in SVG, also the favicon), `assets/` the stylesheets. Compared by
    screenshots at 1440, 1000 and 390 px with the design. Decided on the way:
    - **The text of the cards, departures agreed with the owner:** `schema refresh` and
      `check` show `--base-ref main` (they refuse to run without it); the consumer
      contracts read "Applications bring the queries they run, with the columns and types
      they read" (TESTS_FORMAT.md: the queries, the `.csv` of types optional); the third
      point of `check` is "Install and test: Prove upgrade = fresh install, install as in
      production, run scenario tests and consumer contracts" (the order of `check`).
      "Replica placement" stays: the verify after `install` checks it (a change to
      "replica macros" was reverted).
    - **Every page takes the header of the design** (the drawer button stays below the
      width of the sidebar, hidden on the landing); the widget of the repository is
      left out (it asks the API of GitHub from the reader's browser). `font = false`
      with the font stack of the design: the site asks no other host. The palette is
      `custom`, its colours the tokens of the design (a link and the active item blue
      `#1d4fa8`, not in the design). `Get started` points to the README of
      `examples/starter` and `Docs` to the guide of configuration until their pages are
      written.
  - **The owner's notes of 2026-11-29** (decided, the choices after a discussion):
    - **Landing:** the hero says what ModHouse is (an open-source CLI, what it does) and
      shows its nature: open source, Apache 2.0, a single binary, no service to run
      (the state lives in tables of ClickHouse), works in any CI; buttons Get started
      and GitHub. Two diagrams in HTML/SVG: "Two paths. One schema." (`schema refresh`
      and its proof: base + migrations in one scratch database, the derived `schema/`
      installed fresh in another, the objects compared) and modules and layers on
      `examples/shop` (`shop`: `raw_orders` raw and private → `orders` core and exposed;
      `reports`: `reports__daily_revenue` mart, read by the application billing; the
      rules `module_dependencies`, `no_foreign_writes`, `layer_order`), for which
      `examples/shop` gains `exposes`. No team on a module: `module.yaml` has no owner.
      The headings of the features: Module ownership, Verifiable migrations, ClickHouse
      as the oracle, Data model governance, SQL-first testing, Controlled deployments,
      Cluster and replication support, Adopt existing databases (an eighth card, the
      takeover). "ClickHouse Cloud is not supported yet" stays in "Who it is for". The
      tested versions of the landing are checked by `TestTestedIsDocumented` too. The
      cards show `--base-ref $BASE`; the documentation keeps `main` (the default branch
      of new repositories on GitHub and GitLab, and of the examples).
    - **Pages:** every text says what a thing is, why it is needed and how to work
      with it, and where it helps how it works inside (the manner, not headings). The
      minimal project of Get started writes a migration and runs `schema refresh`, the
      heart of the flow. Pages on how to write tests and how to bring in contract
      development. The commands of `CLI.md` lose their release marks (done).
    - **Every rule is reviewed before the Rules page** (a document in `docs/research/`,
      shown to the owner): whether it is worth having, at which level, whether its
      check reduces to a query of SQL, where it helps. Its outcome may change rules.
  - **The owner's review of the landing (2026-11-29), done:** the diagram of refresh in
    SVG with connectors bound to the nodes, a layout of its own on a phone, scratch A
    and B both joined to the comparison, the caption says what is compared (one server,
    two scratch databases; the schema, not the data); the modules diagram shows a
    rejected read (dashed, crossed, labelled: not only colour) beside the allowed one,
    says that the arrows are the flow of data and that the rules are checks of CI, not
    grants, and that the layer is per object; the texts checked against the spec
    (consumer contracts: columns and types or the queries; tests of migrations; rules
    "detect"; "dependency-aware" order; verify of the deployed objects and replica
    placement; no claim about other tools); the steps as high as the tallest of their
    row; a few sizes of text; the features and "Who it is for" lighter; focus visible.
    Checked at 320, 390, 768, 1024, 1200, 1201 and 1440 px in Chromium (no overflow) and
    every link of the landing; not checked in Safari. Kept for the owner: the eight
    cards (P2), no final call to action.
  - **The owner's agreed final review of the landing (2026-11-29), done; the design is
    frozen until the feedback of the first users:** the new mark, six horizontal bars
    (`theme/assets/logo.svg`, the master and the SVG favicon; `logo-16`, `-32`, `-48`
    snapped to the pixels; PNG of 16 to 512 px, `favicon.ico` and the apple touch icon
    rendered from them; the header draws `logo-32` inline); red and orange stay in the
    mark only. "ModHouse" in the prose of the landing, `modhouse` for the wordmark, the
    binary, commands and paths; no eyebrows above the two diagrams (the headings as the
    other sections); the hero's right side left free on purpose. Checked in the code:
    a failed proof of refresh writes no file (`internal/engine/refresh.go` returns
    before `saveDump` of `internal/cli/schema.go`); the tests of new migrations run in
    `check consistency` on the upgrade path; "exposed" (`exposes`, read by other
    modules) and "public" (a public layer, read by applications) are different and the
    caption says so.
  - **The hero illustration and the black mark (2026-11-29, the owner's briefs):** the
    two short orange bars of the mark are black (`#000000`) in every source, the icons
    rendered again. The illustration is a flat isometric SVG drawn after the approved
    reference (`theme/assets/hero/hero.svg`, about 5 KB, transparent, no mask, no check
    marks): three modules of layers, red and black depending on yellow, under two
    planes of validation. It stands right of the heading and the text from 1380 px, in
    a `<picture>` whose source has the same media condition (a narrower screen loads
    nothing), across the height of the hero and sized by its own ratio, so the hero
    keeps its height and the text its width: about 590 x 345 px at 1920, 560 x 330 at
    1600, 400 x 235 at 1440 (there the end of the heading limits its width).
  - **ModHouse in prose** (the owner, 2026-11-29): README, CONTRIBUTING, every page of
    `docs/` and the READMEs of the examples write ModHouse in prose; `modhouse` stays
    for the wordmark, the binary, commands (also in prose without code formatting),
    file names, paths, URLs, configuration and the code blocks. The rule is in
    CONTRIBUTING.md.
  - **Pages done 2026-11-29** (point 7, in T mode at the owner's word; the outlines were
    not shown one by one): Get started (`docs/GET_STARTED.md`: the three paths, then a
    project from one migration to a deploy, every command and output run on 26.8;
    `schema refresh --module` the first time, when a module has no `schema/`),
    Concepts (`docs/CONCEPTS.md`), CI (`docs/guides/CI.md`: the pull request in the
    order of `check`, the files of `examples/starter` included as they are by
    `pymdownx.snippets`, before a deploy, the deploy; moved from TESTING.md, whose order
    of the steps was wrong), Contracts of consumers (`docs/guides/CONTRACTS.md`), Rules
    (`docs/spec/RULES.md`: an introduction, every check grouped by what it protects:
    migrations, the cluster and streams, boundaries of modules, the data model, the
    project; its default level, where it runs, what it checks, why, parameters and
    exceptions as the code applies them, no exception for a violation of a whole file
    or module), Supported versions (`docs/spec/VERSIONS.md`, the table moved from
    CONTRIBUTING.md), FAQ and Comparison. The levels live in `RULES.md` only:
    `TestRulesReference` reads them there, CONFIG.md keeps the syntax of `rules:`, the
    table of DESIGN.md lost its column of levels; `TestTestedIsDocumented` reads
    VERSIONS.md. The site's navigation: Get started, Concepts, Guides, Operations,
    Rules, Reference, FAQ, Comparison; the header's Get started and Docs lead to their
    pages. Open: the four rules still without an example (`schema_lock_current`,
    `alter_of_templated_object`, `rename_of_view_source`, `dict_query_qualified`) keep
    "Example coming soon"; links to folders in DESIGN.md, ROADMAP.md and
    `upstream/` (pages out of the navigation) are not pages on the site.
  - **The aligned mark (the owner's files, 2026-11-29):** the six bars of the owner's
    colour file, thinner and wider than before (bars 8 on a pitch of 14, short 37, long
    80; red `#f2382b`, yellow `#f6be00`), in the master, `logo-16`, `-32`, `-48`, the
    icons, the header and the hero's slabs; the site's name is ModHouse (header, titles).
  - **`base_ref` in the configuration (the owner, 2026-11-29):** `lint`, `check`, `check
    consistency` and `schema refresh` take the base revision from `--base-ref`, else
    `base_ref` of `modhouse.yaml` (`MODHOUSE_BASE_REF` over the file), so local runs
    need no flag; the CI files keep passing the exact commit. Decided: no built-in
    default (`main` or `master` is the project's choice, not a guess); the ref is read
    as it is, like the flag, not as the merge base; without a base the three commands
    that need one stop before they connect (`usage`). The starter and Get started set
    `base_ref: main`.
  - **The owner's review of the documentation (2026-11-29), done in T mode:** checked
    against the code first. Kept as decided: the fixed grammar of migration names (a
    number of up to 14 digits, the timestamp a convention; no setting) and the re-run
    of a failed migration from its first statement (DESIGN, "Partial failure"); the
    pages now say what `IF [NOT] EXISTS` does not check and what to do after an
    unknown outcome. Done: the site publishes the 19 pages for users only (research,
    upstream, DESIGN, ROADMAP and VISION excluded, linked on GitHub); equivalence of
    schemas, not of data or production, wherever "the same database" stood; the scope
    of the truncation of scenarios and the trust in `test_environment` before the
    first command; one normative section of migration names; goose markers rewritten
    are a cosmetic edit (From goose said otherwise); hand edits of `schema/` with
    their two exceptions; Concepts with a drawn diagram of the three stages (wide and
    narrow SVG, no external runtime) and a table of what checks what, the rules on and
    off by default; Testing as a map of kinds (reads or truncates, where they run, the
    lifecycle of tests of migrations); what a contract of a consumer does not check;
    adopt writes the state tables; deployment as the word of the prose; the labels
    "Configuring a project", "Configuration reference", "Schema and migration policy";
    the bare page names of the prose as links (anchors checked by the strict build);
    the library notes left the CLI spec; Comparison with links to the tools and less
    sweeping claims. Get started is a tutorial the CI runs from the page itself
    (`examples/get_started_e2e_test.go`, with the starter's server): a project on
    `main`, a branch, a migration with a view, a scenario, a passing and a failing
    `check`, a fresh install, a second change and its upgrade. Left for later: search
    and a sitemap with the publication (stage 10); a single template per command of
    the CLI spec.
  - **The landing on the owner's layout (2026-11-29):** `theme/home.html` and
    `landing.css` follow the owner's file: the workflow under its own heading, each step
    linked to its section; the two diagrams; the rules, testing (an illustrative figure
    of a scenario), deployment and the project in git as sections; the audience and
    CI; adoption; the tested versions; a closing call. The grid of eight features and
    the bar of the result left with it. Kept from the site: the illustration of the
    hero (the layout's rule that hid it is not taken), the links to the pages of today,
    the versions as a Jinja list (`TestTestedIsDocumented`); smoke tests "check that
    every object exists" (the layout said "basic model behavior").
  - **The owner's second layout (2026-11-30):** two lead paragraphs in the hero (the
    schema derived from the migrations, boundaries and tests in CI) and one button; the
    steps numbered in plain figures, each linked to its section and back ("Back to
    workflow" shows on the target); shorter captions of the two diagrams; "Faster fresh
    installs" in deployment; the adoption section became the closing call (starter,
    adoption, another migrator); one page width for the header, the page and the
    footer. The header of the site lost Get started (Docs and GitHub, as the layout);
    the page stays first in the navigation. FAQ: ModHouse alongside Airflow.
  - **The reference of the commands (the owner, 2026-12-02; decided after three review
    iterations):** the page of the commands began with 200 lines of output and codes, and
    each command with its algorithm. The plan, a commit per step: (1) the JSON document,
    the error, warning and exit codes to `spec/OUTPUT.md` (done); (2) an overview of the
    commands by task and a card per command — its purpose in one line, the synopsis, what
    it changes, what it needs, an example, a table of flags, then the details as they
    were — first three cards (`install`, `check`, `status`) for the owner to see, then
    the rest, with tests that the overview lists every command and that the examples
    parse (done: in T mode at the owner's word, every card at once); (3) the mechanics of `schema refresh` to a page of their own (done); (4) the `Short`
    of every command equal to the first line of its card, by a test (done; the `Short` of
    `check` had named its steps out of order, and `test` said layer dependencies). Later, a command at
    a time: the wording of the details (done 2026-12-02: every Details in labelled
    paragraphs and lists, and the page of schema refresh in the order it runs; no fact
    dropped, checked by a list of facts and by every code token and link of the old text;
    the Go type names of errors gone, the codes stay).
  - **Walls of text on the other pages (the owner, 2026-12-02):** the playbook, the
    policy, the state tables, the module format, the tests format, the configuration
    guide and CONTRIBUTING in labelled paragraphs and lists, no fact dropped. History in
    the spec (stage codes, dates of probes, the reasons of the driver) replaced by links
    to `research/` where it was already recorded; the SQL of the playbook byte for byte.
    `check consistency` keeps its mechanics in TESTS_FORMAT, linked from its card.
  - **The comparison by feature (the owner, 2026-12-02):** a table of 18 features in
    groups (changes, deployment, ClickHouse, quality, operations, platform) over ModHouse,
    goose / golang-migrate, Flyway, Atlas (Pro), chkit and clickhouse-migrations, with
    the honest gaps of ModHouse (generated migrations, a review interface, Cloud, drift
    in part); a marked cell links to the notes on its tool, a `?` to how the table was
    checked; maturity is a case of "When another tool fits better", not a row. The
    commands overview takes the same groups instead of its column "When". The landing keeps its links (the headings of the
    commands stay).
  - **Landing (HTML):** the hero; the four steps and the result, their text checked
    against the spec (the order of `check`: rules, `Upgrade = fresh install`, fresh
    install, tests; commands with `--base-ref main`);
    key features as cards of a problem and what ModHouse does (modules with owners,
    proven migrations, the server as the oracle, rules of the data model, tests as files,
    safe deploys, clusters and `replicated`); who it is for; where it fits into CI; the
    tested versions; a footer. Short, each with a link: the explanation is on its page.
    The sections below the four steps are drawn in the same style and shown before the
    pages.
  - **Pages,** each first written as an outline and shown:
    - **Get started:** from scratch (`examples/starter`); adopting a current database
      without the history of its migrations; moving from another migrator; the first line
      says which path is whose (whether a table of a previous tool's history is taken
      over).
    - **Concepts:** how it works (migrations → `schema/` and `schema.lock` → checks →
      deploy, the server as the oracle); modules and layers on `examples/shop` (modules,
      layers, naming, streams, tests); tests (smoke, contracts, scenarios, tests of a
      migration); contracts of consumers (the meaning, dependency inversion, the ways to
      bring the files, the example); topologies (`single`, `cluster`, `replicated`).
    - **CI:** the jobs of a pull request and of a deploy, the files of `examples/starter`.
    - **Rules** from `docs/spec/RULES.md`, a section per rule: name, default level, when
      it runs, what it checks, why (the failure it prevents and what it deliberately does
      not check, from this file), parameters, how to allow it, an example (a placeholder
      "Example coming soon" until written; a test lists the rules and the project errors
      without one). The project errors get a section each in the same form. An
      introduction: a project error against a rule, levels, which commands run rules, the
      rules of `--base-ref`, exceptions, rules read facts of `schema.lock`. Grouped by
      what they protect: migrations, the cluster, boundaries of modules, the data model,
      the project. The level table of CONFIG links here.
    - **Examples of rules are tested** (decided 2026-11-28, after review iterations):
      - **Where:** a txtar block inside the rule's section of `RULES.md`, one copy read
        the same on GitHub and on the site (an include of separate files would show its
        directive on GitHub). The block holds a small project (its `modhouse.yaml`, its
        files; a section `base/` for the state of the base branch when the rule needs
        one) and the commands as in a terminal: each `$ modhouse …` line followed by its
        expected stdout, and `[exit N]` when the code is not 0. The example names its
        commands itself (`lint`, `schema refresh` before a rule that reads
        `schema.lock`, `check consistency` for `public_contract` and `down_roundtrip`),
        so the test guesses nothing.
      - **The test** extracts every block and turns it into a script of the e2e runner
        (`e2e/script_e2e_test.go`, testscript; decided 2026-11-28): a temporary git
        repository (a commit `main` from `base/`, empty without one, then the current
        state), `db` only when a command needs the server, each `$ modhouse …` as the
        command `modhouse` with `cmp stdout` and `code N`. The parameters of testscript
        (setup, commands, conditions) become one function shared with `TestScripts`;
        the command `modhouse` also passes `MODHOUSE_DSN`, which the test sets to the
        database of the script, so an example holds no address. The binary runs the
        commands (no shell); stdout and the exit code are compared, stderr is not (the
        names of scratch databases, warnings about old ones); the names of databases are
        replaced in the output as in `TestScripts`. Every example runs in the suite e2e,
        on every environment of the matrix that runs it, an example only where its
        topology matches (a condition); a difference between versions is a finding. A
        changed message of a rule fails the test, which prints the actual output; the
        example is updated by hand (no `-update` for `RULES.md` in the first version).
      - **Facts it rests on** (spec and code, 2026-11-28): `schema refresh` needs
        `--base-ref`, hence the git repository; it runs the project errors only, never
        the rules (`internal/engine/run.go`), so a project that violates a rule
        refreshes; a lock written by hand would fake the server's facts, so an example
        never holds `schema.lock`; `MODHOUSE_DSN` overrides the connection, so an
        example holds no address, and `test_environment: true` only where it refreshes;
        the output of `lint` is deterministic (CLI.md).
      - **Not the golden tests** of `internal/rules/testdata`: they stay, for the edge
        cases (several rules at once, the context set in Go); an example shows one rule
        through the real CLI and its real configuration.
      - **Scope in S:** the mechanism, then examples for every rule and project error,
        the checks of the data model first (the positioning rests on them, and
        `examples/starter` turns them on at `error`). To check at the start: how
        Zensical shows a txtar block (no highlighting, plain text).
    - **Operations:** the migration playbook and policies.
    - **Reference:** commands, configuration, the module format, the tests format, the
      state tables, the codes, the tested versions.
    - **FAQ** and **comparison** (from the reasons recorded in this file and
      [research/ALTERNATIVES.md](research/ALTERNATIVES.md)).
  - **Decided 2026-11-24:**
    - **English only:** a second language would have to be kept in step.
    - **A landing page and several pages of documentation.** Modules and layers get a page
      of their own, with the example database explained on it.
    - **No second copy:** the HTML is built from the Markdown of `docs/spec/` and
      `docs/guides/`. Only the landing page, the FAQ and the comparison are written by hand.
      (*Revised:* the pages of Get started and Concepts above are new Markdown in `docs/`,
      still one copy.)
    - **Sources in the repository, HTML built in CI** by a ready-made static site generator,
      with no generator of our own and no generated files in pull requests. Which one is
      chosen at the start of the stage (*revised:* Zensical, above).
    - **Published on GitHub Pages with the v0.1.0 release,** on the owner's go at that
      moment.
    - **Generated from the code:** commands (cobra), tested versions (the matrix of the
      CI), rules. Each rule gains a description, a default level and an example in the
      code, because today it has only a name. (*Revised:* checked against the code, the
      text in `docs/spec/RULES.md`; a page built from the code would leave the spec on
      GitHub without its tables or put generated files into pull requests.)
    - **The example database is `examples/shop`,** extended where needed, so CI keeps the
      example on the page working.
  - The list of 2026-11-24 below is covered by the landing and the pages above.
  - **Basic usage flow:** a diagram of four steps (define changes, build the schema, check,
    deploy), from the horizontal workflow diagram of 2026-11-23. Its block `Check` follows
    the order of M0a: rules, `Upgrade = fresh install`, fresh install, tests.
  - **Extended usage.**
  - **Where ModHouse fits into CI,** with examples (M6).
  - **Key features** and the problem each one solves.
  - **Who ModHouse is for** (VISION).
  - **Modules and layers,** a page of their own.
  - **An example database** with modules, layers, naming, streaming and tests, with these
    concepts explained on it.
  - **The full reference of commands** and **the full set of rules**, generated.
  - **FAQ.**
  - **Getting started:** a database from scratch; adopting a current database without the
    history of its migrations; moving from another migrator.
  - **ModHouse among the other migrators for ClickHouse** (from
    [research/ALTERNATIVES.md](research/ALTERNATIVES.md)).
  - **Tested on ClickHouse versions:** from the matrix of the CI (`internal/ci/matrix.go`),
    so the page cannot disagree with what actually runs.
  - **Cluster and non-cluster mode:** what differs in each.

### v0.1 parametrisation — placeholders by their place, a portable dump (before the v0.1.0 release)

- **Decided 2026-12-06** (after a research with experiments on 25.5, 26.3, 26.10 and
  26.11, and review rounds): `schema refresh` put placeholders back by matching the
  values of the test server with the DDL (`ddl.Template`, `ddl.TemplateAll`); equal,
  empty, normalised or hidden values made it pick a wrong place without an error. Now a
  placeholder has a **place** — the value of a named setting, the TTL of a table, an
  argument of an engine that names a resource of the environment, a key of a dictionary
  `SOURCE`, the database variable — and nowhere else; refresh writes it back by its
  place, whatever the values. One branch `params`, a pull request per step into it, and
  the branch into `main` at the end, compared with `main` and the branch of PR #16 (the
  matrix of cases, the size of the code, the promises):
  - **1a. The contract** ✅: `sqlfile.Places` / `Misplaced` on the tokens; rule
    `placeholder_place` (error; a module with `schema/`; schema files and both sections
    of migrations; data and access statements not limited); `schema refresh` refuses a
    misplaced placeholder before anything is installed (`UnmodeledError`); the places
    checked against `EXPLAIN AST` and `system.table_engines.syntax` on every version;
    the docs (MODULE_FORMAT "Where a placeholder may stand", the playbook "Values of the
    environment", "If schema refresh refuses").
  - **1b. Refresh by place** ✅: the history keeps per object and place the last statement
    that wrote it (`CREATE`, `MODIFY` / `RESET SETTING`, `MODIFY` / `REMOVE TTL`); the
    DDL of the server gets the text of that statement at each place, the lock keeps
    `'[HIDDEN]'` where the server hides a value; `ddl.Template` and `ddl.TemplateAll`
    removed, and rule `alter_of_templated_object` with them (`placeholder_place` refuses
    a placeholder of a `CREATE … AS`, a `REPLACE TABLE` or an `ATTACH`); an object a
    migration changed is never kept as unchanged; the matrix of the research and of the
    review (`TestRefreshParams`, 33 cases) in the CI on every environment: each case
    right or refused, none silently wrong.
  - **2. A portable dump** ✅ (opt in, `schema dump --portable`: the takeover keeps the
    names of its own variables): `schema dump` puts the recognised secrets (`'[HIDDEN]'` of
    the server and the arguments of the list) and addresses into variables named after
    the object and the place, lists the dependencies of the environment from the
    catalog and the objects it could not classify; refresh never invents a variable.
  - **After the review of PR #19** (2026-12-06): an object a migration touched is always
    written from its history (the comparison with the lock decided nothing any more);
    copies inherit placeholders through chains and `REPLACE TABLE … AS`, a copy of an
    unknown source is refused; a placeholder of `schema/` that migrations replayed from a
    base without a lock write otherwise is refused; secrets of a URL never reach the
    formatter (second review: markers), and a URL in the lock is its placeholder; a portable
    dump makes every URL a required variable and refuses a value hidden at no place;
    `true`/`false` are values of a setting. The corpus checks that a refresh is
    deterministic (the same refresh twice, byte for byte) instead of equal to the plain
    dump; the matrix checks that a second refresh keeps every file.
  - **Second review of PR #19** (2026-12-07): no URL at a place reaches the formatter
    (a marker derived from its value, the literal put back after; no regex), the password
    of its userinfo hidden, its query compared (two datasets differ); a `${` the server
    shows is not a placeholder in a portable dump. A placeholder of a file of `schema/`
    that the scratch install did not run as it is (a base without `schema.lock`, a file
    edited after the base) must be in the file refresh writes, whatever wrote it (a
    copy, the server): otherwise refused (`provenance.lost`, which replaces the check of
    full CREATEs only). The matrix runs every case also as a takeover, and again with
    other values (the same bytes, or the same refusal). A new migration that changes an
    object of another database is refused (the history follows names). A diff shows
    the query of a URL as a tag; an error about a lock entry hides the values of the
    variables; `diff` lists objects equal only through a hidden value (`unverified`).
    Left for later: a URL in a table function inside a query still reaches the
    formatter, and a plain dump on 25.x keeps a token of a URL query in its files and
    lock, as on `main`.
  - **Compared** (2026-12-06, [PARAMETRISATION_COMPARISON.md](research/PARAMETRISATION_COMPARISON.md)):
    of the 33 cases of `TestRefreshParams`, 13 are silently wrong on `main`, 9 on PR #16,
    none on the branch; four placeholders `main` handles in a column, a comment or a query
    are refused.
  - Not now: placeholders in the query of a view, the `REFRESH` of an RMV (a candidate:
    one clause like the TTL), arguments `key = value` of an engine.

### v0.2 — after the switch

- **Moved from the spec and the guides** (stage S, 2026-11-28: the spec describes only
  what exists). The plans of v0.2 that `docs/spec/` and `docs/guides/` carried, word for
  word, by the file they left; each is decided again when its stage comes:
  - `docs/spec/CLI.md`:
    - the table of releases: "| v0.2 | drift gate (`--allow-drift`), `verify` extra
      objects and `--ddl`, `test` `--junit` / `--affected`, `affected`, `--module-set`,
      `init`, `doctor`, formats `markdown` (plan), `gitlab-codequality`, `github` (lint);
      library hooks and executor middleware |";
    - module selection flags: "| `--module-set NAME` | modules of `module_sets.NAME`
      (v0.2) |" and "`--module` and `--module-set` are mutually exclusive.";
    - exit code 2: "drift-gate refusal (v0.2)";
    - lint: "Formats `gitlab-codequality` and `github` are v0.2: `gitlab-codequality`:
      JSON array for `artifacts:reports:codequality` (`description`, `check_name` = rule,
      `fingerprint`, `severity`, `location.path`, `location.lines.begin`). `github`:
      workflow commands `::error file=<path>,line=<n>,title=<rule>::<message>`." (M5
      above decides them otherwise);
    - plan: "v0.2: the drift-gate result and format `markdown`. `markdown` (v0.2) is
      meant for an MR/PR comment; posting it is done by the pipeline. Risk annotations per
      statement are v0.2+ (future ideas).";
    - install, the step after mode detection: "**Drift gate** (v0.2, managed mode):
      compare the database with the schema fingerprint recorded after the last successful
      ModHouse operation (STATE_TABLES.md); differences → refuse with exit 2, unless
      `--allow-drift`." and "The drift gate (v0.2) refuses by default; `--allow-drift`
      (v0.2) overrides it.";
    - adopt, step 2: "Then `BeforeAdopt` hooks (library, v0.2).";
    - verify: "v0.2: extra objects and `--ddl` comparison (TESTS_FORMAT.md); `--ddl`
      needs permission to create a scratch database; outside `test_environment: true`
      (e.g. on production) the scratch install skips objects tagged `external` so that no
      consumer connects to brokers, and their objects are compared by existence only.";
    - test: "`modhouse test --affected --base-ref REF [...]  # v0.2, as --junit FILE`",
      "v0.2: `--junit`, `--affected`." and "`--affected`: only modules changed since
      `REF` plus their transitive dependants.";
    - schema refresh, of `CREATE FUNCTION`: "functions come in v0.2";
    - "## init — v0.2": "`modhouse init [--ci gitlab|github] [--topology single|cluster]
      [--dir DIR]`. Scaffolds a project from the templates of `examples/standalone`:
      `modhouse.yaml`, a sample module with schema, migration, contract and scenario, CI
      pipeline, docker-compose with ClickHouse (cluster: "cluster of one" with macros and
      embedded Keeper). Refuses to overwrite existing files." (stage 10 decides between it
      and `examples/starter` as a template repository);
    - "## doctor — v0.2": "`modhouse doctor [--format text|json]`. Cluster readiness:
      cluster present in `system.clusters`, all replicas reachable, macros `{cluster}`,
      `{shard}`, `{replica}` on every host, Keeper available (and
      `keeper_map_path_prefix` when lock is enabled), `distributed_ddl_queue` not stuck,
      no read-only replicas, replication queue lag, minimal ClickHouse version. Problems →
      exit 2.";
    - "## affected — v0.2": "`modhouse affected --base-ref REF [--format text|json]`.
      Modules with changed files since `REF` plus their transitive dependants, in install
      order.".
  - `docs/spec/TESTS_FORMAT.md`:
    - the line of releases: "v0.2 — `verify` extra / `--ddl`, JUnit.";
    - verify: "| extra (v0.2) | objects in the database declared by no module. Scope: for
      a prefixed module — objects starting with its prefix; when all modules are verified
      — the whole database. Always excluded: state tables, `.inner*` tables
      (UUID-dependent names), `verify.ignore` patterns. Extras of unprefixed modules are
      only detectable when verifying all modules |", "| ddl (`--ddl`, v0.2) | install
      `schema/` of the selected modules into a scratch database, compare canonical DDL
      (see below) object by object |" and "v0.2 adds extra and DDL-different objects.";
      the heading of canonical DDL named `verify --ddl` among its uses;
    - "## JUnit mapping (`--junit FILE`)":

      | JUnit | ModHouse |
      |---|---|
      | `testsuite` | module |
      | `testcase` | `smoke/<object>`, `contract/<object>`, `contract/<consumer>/<name>`, `scenario/<scenario>/<query>`, `dependencies/<object>`, `public_tested/<object>` |
      | `failure` | failure message (diff for row comparisons) |
      | `skipped` | checks skipped by `--skip-tag` or missing prerequisites |

  - `docs/spec/STATE_TABLES.md`: "State tables are excluded from `verify` extras", "This
    lets v0.2 add the fingerprint table without breaking v0.1 deployments." and "##
    modhouse_fingerprints (v0.2)": "After every successful `install`, `adopt`,
    `rollback`, `reapply` the tool records, per module, the canonical DDL of the module's
    objects (same format as `schema.lock`, MODULE_FORMAT.md). The drift gate compares the
    database with the latest fingerprint, not with `schema/` of the main branch — so a
    rollback on a stand is not drift, while manual changes are. Exact DDL defined in
    v0.2.";
  - `docs/spec/CONFIG.md`: "Status: specification for v0.1, unless marked v0.2.";
    `test_environment`: "`verify --ddl` in v0.2"; module selection: "or (v0.2)
    `--module-set NAME`";
  - `docs/spec/MODULE_FORMAT.md`: the kinds: "`function` (v0.2)"; "(functions as
    objects: v0.2)"; `schema.lock`: "Basis for the v0.2 fingerprints (STATE_TABLES.md).";
  - `docs/guides/CONFIGURATION.md`, naming: "A project's own rules come in v0.2 as
    configuration: a query over the catalog of the scratch install, or a forbidden
    pattern of the SQL (ROADMAP, "Own rules").";
  - `docs/guides/MIGRATION_PLAYBOOK.md`, a failed migration: "accepting such an edit on
    purpose is planned for v0.2." and, after `modhouse diff`, "(v0.2: `verify --ddl`)".
- **Entry points and the `catalog` boundary** (decided 2026-11-15,
  [SPLITTING.md](research/SPLITTING.md)): no split into libraries; new entry points into
  the one binary, on one internal boundary.
  - `internal/catalog` first: the model of a database from the server (`ReadGraph`, the
    probes, confirmations, `MarkAggregates`, columns) apart from `engine` and from the
    lock format; pinned by `architecture_test.go` (done 2026-11-16: `ddl` and `sqlfile` no
    longer import `project`, the kinds of objects are `internal/kind`, and the test is a
    list of layers in which the server's stack knows no project);
  - `modhouse catalog --format json`: the snapshot as a documented JSON format (objects, kinds,
    engines, columns, references with who confirmed each, comments, aggregates) — the
    public interface for tools in any language, instead of a public Go API;
  - `validate` on a bare folder of SQL without `modhouse.yaml` and modules: the rules
    that need no layout (`on_cluster`, `idempotent_ddl`, `no_set`, `hidden_secret`,
    `materialize_after_add`, `rename_of_view_source`) for projects migrating with
    another tool;
  - `modhouse docs`: lineage and documentation from `schema.lock` (the graph by layer,
    public objects with COMMENT and columns, the impact of a change); no server.
- **Naming standards** ✅ (decided and done 2026-11-15): rule `naming` with patterns by
  kind, role and engine instead of kind only — `naming: {standard, kinds, roles,
  engines}`; built-in standard `recommended` (POLICY.md:
  `v_`, `mv_`, `rmv_`, `dict_`, `raw_`, `{engine}_` for streams: `kafka_`, `nats_`,
  `rabbitmq_`, …), overridden or dropped per key; roles from the graph (`stream`: a
  table of any streaming engine — Kafka, RabbitMQ, NATS, FileLog, S3Queue, … —, its
  pattern may name the engine as `{engine}`; `raw`: the `TO` target of an MV that fires
  on a stream), engines by pattern (any engine: `Distributed`,
  `Buffer`, `*Log`, …); the most specific pattern applies, a name with the pattern of
  something the object is not is refused (a table `v_x`, `raw_x` that nothing streams
  into); the base revision of a scratch install is not checked by it (found on
  examples/shop: turning the rule on refused the base of `check consistency`).
  examples/shop on `standard: recommended`: `orders` → `raw_orders`, `mv_kafka_orders` →
  `mv_raw_orders`.
- **The library CI in Go** ✅ (decided and done 2026-11-15): the environments of the
  CI (ClickHouse in Docker per release, topology and server config, ports and compose
  projects, waiting for the servers, the suites of go test, logs and cleanup), ci-local,
  test-examples, test-cross and cover moved from shell in the Makefile into
  `internal/ci` (`go run ./internal/ci`, stdlib only, not in the binary); the releases
  are listed once (`internal/ci/matrix.go`) and the workflows read them as JSON (`matrix`
  job, `fromJSON`) instead of four copies in YAML and the Makefile; the Makefile keeps
  one-line shortcuts. A project's CI needs none of it (`modhouse check`). Still Later:
  integration tests that start their environment themselves.
- **Next fix: parallel fresh install by graph levels** ✅ (decided and done 2026-11-14,
  first in v0.2). A fresh or scratch install creates the objects of one level of the dependency
  graph (`after` of the lock) at the same time over N connections (default 4), each
  statement waited for as today; a barrier between levels and between the groups of
  order C (per module passive and triggers, then the tail, initiators by level too).
  Migrations stay linear.
  - **Expected:** on a cluster, waiting for distributed DDL can dominate setup time.
    Parallel statements within a level reduce that wait. A single server can gain less.
  - **Correctness:** a barrier waits for every statement of its level; errors of a level
    are collected and reported in a deterministic order (by lock order), the next level
    does not start. A re-run after a partial failure works as today (`IF NOT EXISTS`,
    the module recorded after the tail). A missing edge of the graph becomes a flaky
    failure instead of a hidden one: the proof of order of `schema refresh` guards it.
    The connection pool holds at least N connections; the lock and its heartbeat are
    unchanged. `install.parallel: 1` keeps the sequential install.
  - **Tests:** the order of every level (a statement of level k+1 starts after every
    statement of level k ended, from `system.query_log`); a failure in the middle of a
    level (the others of the level finish, nothing of the next starts, a re-run
    completes); the adoption rehearsal, the corpus and examples/shop pass.
  - **Outcome** (2026-11-14): `install.parallel` (default 4; `engine.WithParallel`), levels
    per part of a module; **the tail stays one by one** (flows start there, and a failure
    stops the next ones from starting: `TestPartialOnCluster` caught a parallel tail
    starting an RMV next to a failed initiator); the scratch installs of `check
    consistency` are parallel, those of `schema refresh` and its proof one by one (their
    references are what refresh checks). Tests: `TestLevels`, `TestParallelInstallByLevels`
    (query_log: a level starts after the previous one ended; fails with the barriers
    removed), `TestParallelInstallFailureInLevel`. With `CI_JOBS=4`, the sum of the 16 CI environments
    went from 2043 to 1902 s, the clusters 1163 → 1024 s (−12%), single servers unchanged; wall
    547 s.
  - **Later, if CI is still slow:** asynchronous submission within a level
    (`distributed_ddl_task_timeout = 0`, the barrier reads the tasks of the queue as
    `state.UnfinishedDDL` does), at the cost of matching statements to queued tasks and collecting
    errors at the barrier. Not taken: submitting everything asynchronously without barriers (order
    on a host holds only with `pool_size = 1`, and statements after a failed one still
    run). Upstream candidate: a shorter confirmation delay of `ON CLUSTER`
    (research/SERVER_AND_RULES_IDEAS.md), once its cause is verified.
- **Hardening follow-ups** (deferred from v0.1 hardening to keep it to what makes a
  fresh install and adopt correct):
  - **More of the corpus**: *Laminar and Uptrace done 2026-11-13* (docs/research/CORPUS.md:
    parameterised views, CoalescingMergeTree, vector indexes, five dictionaries, a
    `Merge` table; found an unqualified dictionary `QUERY` and views over a dropped
    table; a missing object is reported once per object). Left: a schema with
    refreshable views and Distributed tables in plain SQL when one is found.
  - **Committed cross-version lock fixtures** (considered in H6, not taken): the lock of
    the cross-version project written on every release and committed, each matrix
    environment adopting against all of them — every pair including nightly releases
    as checkers without a job of several servers, and a git history of how each release
    prints DDL; not taken because the generated locks must be regenerated with every
    change of the fixture or the matrix. `make test-cross` builds the same locks at
    test time.
  - **SQL functions and named collections** (former H7). Several environments on one
    cluster (databases `stage1`, `stage2`) are a target scenario, and these objects are
    server-global, so they must not collide:
    - **functions are immutable and versioned by name** (`sales_norm_phone_v2`): a body
      is never replaced in place, new behaviour = new name, the old name is dropped by a
      migration once no environment uses it; `install` that finds an existing function
      with another body fails instead of replacing it (a neighbouring environment may
      depend on it); a function name carries the module prefix; lock key
      `function:<name>` (own namespace);
    - **named collections are referenced, not created:** their contents (brokers,
      passwords) differ per environment, so the infrastructure creates them (config.d
      or its own process); ModHouse checks before applying that every referenced
      collection exists.
    - **DDL without environment values** (decided 2026-11-08 after H9): the values that
      differ between environments — hosts, brokers, credentials, buckets, prefixed
      topics and groups — belong in named collections (one per external system,
      table-specific keys overridden in the DDL) and the topology in macros, so that
      the DDL is the same everywhere and `schema refresh` is a plain dump (verbatim when
      unchanged, the server's text when changed); what defines the data (format,
      columns, TTL) stays in the DDL. A recommendation, not a requirement: `${VAR}` in
      SQL stays supported (refresh by provenance of H11 — the fallback path). Deliverables: a guide (`docs/guides/`), `examples/shop` with a Kafka table
      and a dictionary on collections, an optional rule `env_values_in_ddl` (off by
      default: string placeholders in DDL as debt), and server facts before the guide
      recommends anything — a changed collection does not change the DDL (drift
      invisible to `verify`: does a Kafka table read it at CREATE / ATTACH only?),
      storage of SQL-defined collections on a cluster (Keeper or `ON CLUSTER`), the
      grants a migration user needs (use without `show_named_collections_secrets`), on
      25.5 and the matrix.
    - server facts for both (SERVER_FACTS.md, 2026-11-06): the body of a SQL UDF from
      `system.functions.create_query` (`origin = 'SQLUserDefined'`), the edge view → UDF
      from `query_log.used_sql_user_defined_functions` of the scratch `CREATE` (25.8+;
      the stored view has the UDF inlined); collections from `system.named_collections`.

    Done when: a UDF used by a view and a Kafka table using a pre-created named
    collection install, verify, refresh; two databases on one cluster share the
    function; a changed function body without a new name fails; a missing collection
    fails before the first statement.
  - **Topology 2 shards × 2 replicas on every release of the `cluster` mode** (former H8;
    M0 adds the compose and runs 26.10 on it): `replicas: one` per shard, quorum per shard, state tables; the refusal of Cloud covered by tests.
  - **`SET` in SQL files** (from H1, decided 2026-11-05: refused for now, rule
    `no_set`). goose sends statements one by one through the `*sql.DB` pool, so a `SET`
    reaches the next statement only while the pool hands out the same connection, and it
    stays on that connection for later files, state writes and checks (both verified on
    25.3). Options when a project needs `SET`: (B) collect the assignments of a file
    section, drop them from the SQL and pass them as query settings of the whole file
    (VVVi clickhouse-migrations; also applies to statements before the `SET`); (D) keep
    goose for versioning and the journal only (a Go migration per file) and send the
    statements from ModHouse, each with its own settings, so a `SET` applies to the
    following statements as in `clickhouse-client` — a change of the migration engine to
    record in DESIGN. Related: the static rules split statements with `sqlfile` while
    goose executes with its own parser; the two may disagree on a file (D would remove
    that).
  - **Keeper errors reading the queue of distributed DDL** (K2 of GUESSES.md). On a
    cluster whose queue is past `distributed_ddl.max_tasks_in_queue` (default 1000)
    ClickHouse deletes tasks while the queue is read; under parallel DDL (the
    integration tests on a long-lived local cluster, on master too) five retries are not
    enough and `install` fails with code 999. Options: more retries with backoff,
    reading only the entries of the last runs (the queue is ordered by `entry`), or
    treating a vanished entry as finished.
  - **R2 for live flows:** across migrations, a warning when a trigger is created on a
    table a running initiator already writes into ("data before now is not in `<mv>`,
    backfill"), together with **backfill on attach** below.
  - **More facts from the server** (decided 2026-11-06, SERVER_FACTS.md):
    - migrations: an `ALTER UPDATE / DELETE / MODIFY` is done when its mutation is
      (`system.mutations.is_done` on every replica), a failed mutation
      (`latest_fail_reason`) fails the migration instead of being accepted silently;
    - preflight: a warning when `distributed_ddl.pool_size` is 1 (parallel scratch drops
      and parallel install serialise, `system.server_settings`); optionally a Keeper
      path of a `Replicated*` table already used by another table (`system.zookeeper`),
      e.g. two environments with one path;
    - verify: Kafka initiators actually consume (`system.kafka_consumers`: assignments,
      `exceptions`), no consumers left after a scratch database is dropped.
  - **Parallel install by graph levels:** the next fix, at the top of v0.2.
  - `graph --format mermaid|dot`; percent-encoded file stems for names that cannot be
    file names; typed vars if non-string placeholders in changed objects turn out
    common; more schemas in the foreign corpus.
- **Several databases in one project:** both models allowed — a module is a database
  (`module.yaml: database:`) and modules spanning or sharing databases (objects
  qualified per module or per folder); to decide: where the state tables live (one
  service database), how references across databases resolve in the graph and the
  dump, `${VAR}` for database names per environment, layer rules across databases,
  adopt and verify per database. Found in the hardening review (v0.1 has one database).
- **Deploy and layout:** guide for deploying DWH from a dedicated CI job instead of the
  container entrypoint; moving modules to a separate repository; `module_sets` and
  `--module-set`.
- **Safety:** drift gate with schema fingerprints (`modhouse_fingerprints`); `verify`
  extra objects and `--ddl` (the destructive-change guard: rule `destructive_change`
  of M0).
- **Data checks of the upgrade path** (decided 2026-11-14). Today `check consistency`
  compares DDL and the tables each view fires on, the migrations of the upgrade path
  run on empty tables, and scenarios run on a fresh install of HEAD only. A migration
  that loses rows (a table re-created without copying them), breaks a flow after the
  upgrade, fails on real values (a `MODIFY COLUMN` cast, a failing mutation) or
  computes a wrong backfill passes CI. Tests of a migration written by the author moved
  to stage T (2026-11-23). The automatic parts stay here until they are proven not to
  hinder valid schemas; they share one pair of scratch databases (A: `schema(REF)` +
  migrations, B: fresh `schema(HEAD)`):
  1. **Rows only migrations insert** (automatic), checked first: an object of A
     (empty `schema(REF)` + migrations) holding rows that the same object of B does
     not is reported, with the advice to declare small reference data as a view over
     `VALUES` in `schema/` (DESIGN, Limits; Plausible's journal in the corpus).
  2. **Migrations on data keep the existing rows** (automatic). A is filled before the
     migrations: every root (a table no object writes into) gets generated rows, the
     views carry them on, RMVs are refreshed and dictionaries reloaded. Every object
     holding data is snapshotted, the migrations run, and every object a migration does
     not declare as changed (below) must hold the same rows in the columns it had,
     under its new name after a `RENAME` / `EXCHANGE`. A column whose type changed is
     compared after a cast to the new type; a dropped column is not compared (the
     destructive-change guard covers it). A migration the server refuses on these rows,
     or whose mutation fails (`latest_fail_reason`, the item "More facts from the
     server"), fails the check.
  3. **Flows after the upgrade equal a fresh install** (automatic). Every table of A
     and B is then truncated, the same generated rows go into the roots of both, RMVs
     are refreshed, dictionaries reloaded, and every object holding data is compared:
     a view that stopped firing, a lost link of a chain, an aggregate whose meaning
     changed (the class of an MV that stopped firing on the upgrade path, which the
     fires-on comparison catches only partly).

  What follows the tests of a migration of stage T: optional checks after its `Down`;
  `--all-migration-tests` runs each older test from the ref that added it; rule
  `data_migration_test` (off by default) warns about a migration that changes rows
  without a test.

  Common to the three parts:
  - **Declared changes.** A migration lists the objects whose rows it changes on
    purpose: `-- +modhouse changes: <object>[, …]` (one annotation family with
    `-- +modhouse allow` of M0). The lexer finds
    the statements that obviously change rows (`ALTER … UPDATE / DELETE`, `DELETE
    FROM`, `TRUNCATE`, `INSERT` into an existing table, a re-created table); one of
    them on an object not listed is a warning of `validate`, so the list stays honest.
  - **Preconditions** (Liquibase `sqlCheck` with `HALT`, decided 2026-11-23): `-- +modhouse
    require <query>` runs before the first statement of a migration and stops it on
    false or an error, which is the cheap place to stop without transactions. It must
    stay true on a re-run after a partial failure. Not taken: `MARK_RAN`, which records
    a migration that did not run.
  - **Postconditions** (Sqitch verify, Liquibase `sqlCheck`, chkit `assert_backfill`;
    moved here from the tools survey and Later): `-- +modhouse assert` queries after
    the statements of a migration, each must return true (e.g. row counts after a
    backfill); false or an error is a `failed` event. They run on production, in
    part 2 and in the tests of a migration, so CI exercises them on data.
  - **Generated data.** The generator of the corpus (H13b,
    `internal/engine/corpus_data_integration_test.go`) moves into a package of its own
    (fill, snapshot, comparison: rows as text, aggregate states finalized, merging
    engines `FINAL`, order-sensitive functions excluded, floats rounded; dates in a few
    partitions, `is_deleted` 0/1, one thread per insert, merges and TTL merges
    stopped). The seed comes from `consistency.data.seed` or is random and printed on a
    failure (`MODHOUSE_TEST_SEED` reproduces it). Random strings fail every cast to a
    number, so the rows of a root may come from fixtures instead
    (`consistency.data.fixtures`: CSV or JSONL per table, or the `given/` of the scenarios of
    `REF`); generated rows fill the other roots.
  - **What cannot be filled or compared** is reported as such, never as equal: roots of
    streaming engines (`external`; the views over them fed through their targets where
    possible), dictionaries over sources outside ClickHouse, columns of
    non-deterministic values (`now()`, `rand()`, `generateUUIDv4()` in a `DEFAULT`, a
    view or an RMV: found where the expression is visible, otherwise listed in
    `consistency.data.ignore: {object: [columns]}` with a reason), roots beyond the row
    budget (`consistency.data.rows`).
  - **Cluster topology:** `SYSTEM SYNC REPLICA` before every snapshot, `Distributed`
    written synchronously, an RMV of one replica refreshed on its replica. Taken from
    Later for this: statements about a single-replica object (`ALTER` / `SYSTEM
    REFRESH VIEW` of an RMV, in a migration or a check) are sent to the replica that
    has it; today they reach only the server ModHouse is connected to
    (MIGRATION_PLAYBOOK, refreshable MVs; found in stage 8).
  - **Cost and switches:** on in `modhouse check` and `check consistency` by default;
    `--no-data` / `consistency.data.enabled: false` turn parts 1–3 off; `--isolated`
    and `--parallel` apply. Measure the cost on `examples/shop`.
  - **Output:** per module and object `kept`, `changed (declared)`, `lost rows`,
    `differs from a fresh install`, `inserted by migrations`, `not compared (reason)`,
    with a few differing rows; json `consistency.data`; exit 2.
  - **Not covered:** rows arriving while a migration runs on production (items "R2 for
    migrations and live flows", "Backfill on attach"); volume and duration (item "Size
    in `plan`").
  - **Docs:** spec CLI and CONFIG, TESTS_FORMAT, MODULE_FORMAT
    (`changes`, `assert`), TESTING guide, DESIGN (Check zones, Limits),
    MIGRATION_PLAYBOOK (testing a backfill, reference data).
  - **Accepted when** each injected defect is caught by its part on both topologies: a
    reference row inserted by a migration (1), a table re-created without its rows and
    `MODIFY COLUMN String → UInt64` over non-numeric rows (2), an MV dropped without
    `SYNC` and created again (3), a backfill with a wrong expression (an assert).
    examples/shop gets an assert on its backfill; the corpus upgrade paths
    (Langfuse, Highlight, Trench) pass parts 1–3 or list each difference with its
    reason; the adoption rehearsal passes; ci-local green.
- **To discuss** (recorded 2026-11-14, not decided): server-side fixes in ClickHouse
  instead of compensations in ModHouse, and more CI checks and DWH rules —
  [research/SERVER_AND_RULES_IDEAS.md](research/SERVER_AND_RULES_IDEAS.md).
- **CI:** `affected`, `test --affected`; markdown plan (JUnit, `gitlab-codequality`,
  `github`: M5); `init` and example `standalone` (GitLab CI + GitHub Actions).
  **CI templates** (decided 2026-11-08, after H12 and the published binaries): a
  composite GitHub Action (`action.yml` in this repository: installs a released
  `modhouse`, runs `modhouse check` with the base ref of the pull request) and a GitLab CI
  template (`include:`, `BASE=$CI_MERGE_REQUEST_DIFF_BASE_SHA`), both exercised on
  `examples/shop` by the library CI.
- `doctor`.
- **Objects skipped by tag:** a module bootstrapped with `--skip-tag` (e.g. `external`)
  never gets those objects from a later `install` without the flag, and `verify`
  without the flag then fails. `install` should create the schema objects it
  no longer skips (idempotent `IF NOT EXISTS`), and `status` should show them as
  pending. Found in stage 7.
- **Rule set `clickhouse-best-practices`** (decided 2026-11-23): turned on as one set,
  each rule a warning by default and configurable as in M0: a `JOIN` with a plain table in
  an MV, a Replacing table read without `FINAL` / `argMax` / `GROUP BY`, partitions too
  fine for the retention, `ORDER BY tuple()` of a fact table, an `ALTER` that rewrites
  data against one that changes metadata (also in `plan`), long chains of views, many
  views on one table, a dictionary without `LIFETIME`, money in `Float`, `DateTime`
  without a time zone, promises of role prefixes (`dim_`, `fct_`, `agg_`). Separately:
  the owner of a module, declared consumers, versions of public objects.
- **Own rules as configuration** (decided 2026-11-14, instead of Go rules): under
  `rules.custom` in `modhouse.yaml`.
  - *A query over the catalog* (the main kind): run by `modhouse check` after the
    scratch install; every row is a violation, its `name` column the object (policies
    exempt it, the output points at its schema file), `message` a template of the
    columns. E.g. a MergeTree table without TTL, a `Nullable` column in the sorting
    key. The contract is SQL and `system.*`, kept stable by ClickHouse, not by ModHouse.
  - *A forbidden pattern of the SQL* (run by `validate`, no database): a regular
    expression with a filter by kind and section, e.g. `FINAL` in a view.
  - **Direction, not a decided design (2026-11-23): the implementation is to be discussed
    before it is planned.**
    - **A rule as a SQL file** (`rules/<name>.sql`, every row a violation, the level in
      `rules:` as for a built-in rule) rather than a query in YAML. SQL is the language of
      the users and adds no dependency. Embedded engines were measured on a minimal
      program: Starlark, Lua and wazero about +1.5 MB, CEL and goja about +9 MB, OPA +20 MB
      with 182 dependencies. A rule as an external program needs a runtime in CI and runs
      code from a pull request; after M1 a project can process `--format json` itself.
    - **Facts of ModHouse next to `system.*`:** objects, layers, references, statements of
      migrations, passed as external tables with the query, so nothing is created in the
      database. Probed on 25.5 and 26.10, with `readonly = 2` refusing `INSERT` and `DROP`.
      `readonly` does not bound a heavy query, so a rule needs a time limit.
    - **Built-in rules that could follow.** The 11 checks of the model (`layer_order`,
      `single_writer`, `raw_single_writer`, `stream_consumed`, `stream_errors`,
      `unread_objects`, `aggregate_target`, `forbidden_names`, `public_documented`,
      `public_tested`, `one_view_per_stream`) were rewritten in SQL over facts exported
      from the model: on the test project `layers` 36 of 36 violations matched by rule
      and file on both releases (`one_view_per_stream` has no case there, so it is
      unproven). If they match on the corpus too, they could become embedded SQL files of
      this mechanism and leave the Go code.
    - **Stay in Go:** project errors (they stop before any connection) and the rules of
      the text and history of migrations (lexer, positions, git).
    - **Open:** the set and the stability of the fact tables (a public contract); where the
      layers and roles are computed; messages and notes of a SQL rule; that these rules run
      only in `check`, while the Go rules also run in `lint` without a database; whether
      the kind of a regular expression above is still needed; `naming` and
      `public_contract` (not probed); whether moving the built-in rules saves code at all,
      since the prototype returned no messages and took its facts from the Go model.
- **Public API, opened by need** (DESIGN.md, "Public API"): a thin public package in
  front of `internal/engine`; first embedding (`New`, `Plan`, `Install`, `Status`;
  example `embedded`), then the Go types of the JSON reports, rules last and only if
  the rules of configuration do not cover a need.
- Recipes: RabbitMQ ingest, batch-insert service with contracts, S3Queue.
- **Backfill on attach:** a migration kind executed once when a module is installed on an
  environment where its upstream flows already run (the hardening stages only warn).
- Public announcement of the open-source project.
- **From the tools survey of 2026-11-13** (docs/research/TOOLS_SURVEY.md, section 14).
  Taken at once: the values of variables are hidden in logs, errors and `failed` events
  (zifter), and the lock is checked before every statement (chkit). Decided with the
  user 2026-11-14 and done: rule `materialize_after_add` (new migrations only, exempt
  by policy); the SQL of a dry run and the statement log are printed from the source
  (placeholders), `--show-values` prints the values; secrets in named collections
  (playbook).
  Not taken: rules for MergeTree settings fixed at creation and for illegal
  `MODIFY ORDER BY` (the server refuses both, and `check consistency` catches them in
  CI). Proposed for v0.2:
  - `install --expect-plan <hash>`: the plan is recomputed under the lock, and the run
    refuses when it differs from the one approved in CI (Ptah `--expect-sequence`).
  - **Resume of a killed long statement.** Every statement of a migration gets a
    deterministic `query_id`, recorded before it is sent. A re-run looks it up in
    `system.processes` / `system.query_log` of every replica: it waits for a running one
    and does not repeat a finished backfill (chkit `mode=async`).
  - **Fingerprints of the statements** for a resume: a completed statement that changed
    is refused (chkit).
  - **Postconditions of a migration** (Sqitch verify, Liquibase `sqlCheck`): moved to
    "Data checks of the upgrade path".
  - **Size in `plan`:** the rows and bytes of the objects a statement changes
    (`MODIFY COLUMN` on 1.8 TB), from `system.tables` / `system.parts` (Bytebase).
  - **Undecided** as a third outcome of `verify` / `adopt` / consistency. Something that
    could not be read (a missing grant on `system.view_refreshes`) fails instead of
    comparing equal (Ptah).
  - **An edited applied migration, on purpose** (a cosmetic edit is handled in M0):
    `-- +modhouse accept <sha256>: <reason>` in the file (Liquibase `validCheckSum`), so
    the decision is reviewed in the pull request and holds on every environment. To
    settle: which `Down` a rollback runs after a `Down` was fixed (today the one in the
    journal). Not taken: Flyway `repair`, which rewrites the history per environment and
    can hide an edit.
  - **A supported rename of a module:** `formerly: [reports]` in `module.yaml`, so the
    journal of the old name counts as the history of this module (Liquibase
    `logicalFilePath`). Until then a rename with a change of schema is stopped by the check
    of bootstrap in M0. To settle: the module recorded in new events, and `rollback` of a
    version applied under the old name.
  - **Server facts and playbook:**
    - the cutover rebuild without pausing writers (mirror MV → barrier →
      `ATTACH PARTITION ALL FROM` → verify → `EXCHANGE` → reconcile, chkit);
    - async inserts with `wait_for_async_insert = 0` lost on `EXCHANGE`, and 741
      `TABLE_UUID_MISMATCH` at the swap;
    - a replace-mode RMV into a `Replicated*` target in an Atomic database (refused by
      the server per chkit #665; an exact rule here, as ModHouse knows the database
      engine);
    - how `system.tables` names the `ObjectStorageQueue` family against
      `graph.streaming_engines`;
    - changing the target of an MV by DETACH → ALTER → ATTACH (Alembic).
  - **Not taken:**
    - rename guessing (housekeeper): it produces the `RENAME` of a view source that rule
      `rename_of_view_source` refuses;
    - locks on mutations (Liquibase);
    - history in `ReplacingMergeTree` with asynchronous mutations (Alembic);
    - one history per shard (Flyway / Liquibase `{shard}` paths).

- **ClickHouse Cloud** (decided 2026-11-23: after M7, not before the release; it stays
  refused by preflight). First a short probe on a real service, then an estimate:
  - `MergeTree` and `Replicated*` become `Shared*`, so `schema.lock` from a CI on plain
    ClickHouse differs from production and the comparison has to handle it;
  - whether `KeeperMap` and `system.zookeeper` are available (the lock, unfinished DDL):
    the documentation does not say;
  - `ON CLUSTER` is ignored with the Shared Catalog (changelog of 25.12);
  - no local server: CI needs a paid service and secrets.

#### Public schema bootstrap pilot (H14b)

**Proposed experiment, 2026-12-16.** Extend H14(b), not the existing foreign-schema
corpus (H9/H13): the upstream project keeps its own migrator. Demonstrate that a real
ClickHouse schema can be exported from the database created by that migrator, installed
as a portable snapshot, and then upgraded by the same upstream tool. Measure the actual
benefit; no performance improvement or third-party compatibility is claimed in advance.
Run after the schema-manager workflow (portable dump with retained bindings, schema-only
install and external baseline) is available; this is an opt-in research/demo task, not a
new v0.1 release gate or a mandatory job for the full CI matrix.

- **Candidate and feasibility first:** [PostHog](https://github.com/PostHog/posthog),
  core ClickHouse migrations in `posthog/clickhouse/migrations/`. The upstream
  [migrate_clickhouse command](https://github.com/PostHog/posthog/blob/master/posthog/management/commands/migrate_clickhouse.py)
  supports `--upto`, `--fake`, `--plan` and `--check` on the inspected source.
  Verify these on the chosen pinned release; do not assume the number of migration
  files equals the number of changes executed. Select two compatible upstream boundaries
  X and Y, a supported ClickHouse version/image and the smallest upstream-supported
  isolated topology (a cluster of one if required). PostHog's current development
  Compose uses a PostHog-specific ClickHouse image; verify whether a standard supported
  ClickHouse image works at a suitable upstream release. Document any required custom
  image, external services, feature settings, and code/licence boundaries. Fetch pinned
  source/images rather than vendor upstream code or generated DDL; use only synthetic
  data and disposable Kafka topics/groups, databases, Keeper paths and credentials.
  If the minimum reproducible setup or compatibility needs disproportionate effort,
  record the blocker and try Sentry Snuba or an existing corpus project (e.g. Highlight)
  **using its own migrator**, not a ModHouse replay of extracted SQL. No new upstream-
  specific features in ModHouse for this experiment.
- **Reference and bootstrap proof:** run the unmodified upstream migrator to X on an
  empty isolated database A, capture the canonical inventory, actual applied migration
  set and required seed/reference data. Export its live schema with ModHouse; review
  external dependencies and retained environment-specific variables. Keep the external
  migration journal out of the managed schema by explicit scope/configuration.
  Install the snapshot in a second clean environment B with its own values;
  compare A and B with `modhouse diff`, after normalizing only intentional environment
  differences and excluding only known tooling metadata. Ensure required objects exist,
  including dependencies and MV targets; prove selected view/dictionary/stream behavior
  with synthetic fixtures when present. Report unverified hidden values, external
  dependencies and any excluded scope; structure equality is not data equality.
- **Continue with the same migrator:** only after successful snapshot installation and
  verification, restore an exact external baseline X using the upstream mechanism
  (PostHog: evaluate `--fake --upto X` on the pinned release) or a project-owned journal
  restore script. Confirm the complete applied set and necessary non-DDL/seed effects,
  not just the largest migration number. Check no pending migrations up to X (PostHog:
  `--check --upto X`), then use the upstream plan up to Y to verify that only the
  X-to-Y delta is pending. Run that delta with the upstream tool on both A and B,
  compare their schemas and representative behavior again, regenerate the Y snapshot
  from A retaining the user bindings, and compare with a fresh installation of it. If the
  baseline or skipped data effects cannot be reconstructed safely, report the partial
  result; never fake arbitrary migrations to obtain a passing benchmark. ModHouse
  does not adopt either source or target, and does not own the upstream journal.
- **Measure fairly:** compare the real stock fresh-database path to X or Y against
  ModHouse snapshot installation **plus** required baseline restoration and seed work
  to the same boundary. Use matching versions/topology, equivalent prerequisites,
  identical resource limits and configuration, clean databases per run, no cached
  preinstalled schema, and at least three repeated runs where practical. Record raw
  timings and median/range; separate DDL/bootstrap, baseline, and verification timings.
  Exclude image download and unrelated application startup consistently, disclose the
  one-time cost of generating the snapshot and any upstream squash/bootstrap shortcut.
  Record the actual executed migration count and object counts by kind. Do not claim
  a speedup based on an artificial replay of all historical files or on incomplete
  provisioning.
- **Deliverable and acceptance:** an opt-in reproducible script/Compose recipe and a
  short report under `docs/research/`, with exact upstream/ModHouse/ClickHouse versions,
  commands, config (no secrets), scoped inventory, baseline proof, diff and functional
  verification results, measurements and limitations. Successful *full* demonstration
  requires both the snapshot equivalence and the upstream delta proof above on at
  least one real project. A failure, unsupported feature or absence of useful speedup
  is a valid research outcome, not a reason to silently change scope or expand the
  core architecture. A successful, reproducible result may later be considered for
  the docs or landing page; neither is a deliverable of this task.

### Later

- **A mode over HTTP only**, on a real need (an environment where the native port is
  closed). M0 refuses such a DSN. It needs `wait_end_of_query` forced on every statement
  (with it a failure on one host is seen), an answer for a cancelled statement that goes
  on running on the server while the lock is released, and an environment of its own in
  the CI.
- **Repeatable migrations: return or not (open question).** Removed in M0 because they
  were a second source of truth next to `schema/`, with data defects and no known user.
  Reconsidered only on a real need, with the requirements in
  [research/REPEATABLES.md](research/REPEATABLES.md).
- `portable`, on demand ([SPLITTING.md](research/SPLITTING.md#portable-a-schema-moved-between-clusters)):
  `modhouse schema export` / `import` of a live schema between clusters without a project
  — placeholders by rule, streams created last or skipped, secrets by rule or refused, a
  change of topology as an explicit transformation checked by the server, the proof by
  `diff`; built on `catalog`. The server's `--dump-schema` (ClickHouse#117784, 26.6+,
  once merged) as an oracle of order and a backend of the dump; placeholders and refresh
  from history stay ModHouse's.
- **A project as one package**, on demand: `install` from a file or stdin for an
  application that keeps its modules in `go:embed` or an artifact store. Until then a
  wrapper unpacks them into a temporary directory. Needs a format, checks of paths, links
  and sizes, and a source of the base revision for `--base-ref`.
- Not taken (decided 2026-11-23): executing or rolling back one chosen version with the
  newer ones left applied. It leaves a gap that the next `install` refuses as out of
  order; `reapply` covers fixing one migration on a stand.
- Not taken (SPLITTING.md): the test framework, an executor of install plans and the
  corpus as separate parts; public Go packages until an outside user asks.
- Impact analysis and lineage export from the object graph of `schema.lock` (the
  ordering itself came with H3 / H4).
- DWH layers and model checks beyond H15 ([DWH_LAYERS.md](research/DWH_LAYERS.md#later)):
  layers by folder and tag (`groups:` with a `layer:`); more standards (dbt `stg_` /
  `int_` / `fct_` / `dim_` / `mart_`, Kimball, Data Vault `hub_` / `lnk_` / `sat_`,
  medallion `bronze_` / `silver_` / `gold_`); shape promises of role prefixes (`dim_` →
  ReplacingMergeTree or a dictionary, `fct_` → partitioned by a date, `agg_` →
  `AggregateFunction` columns, `_history` → validity columns); layers as databases
  (needs more than one database per project); superseded versions (`X_vN` unread
  while `X_vN+1` exists); writes across layers by migrations
  (the server's `query_log` of the scratch run); actual reads per layer and dead objects
  from `system.query_log` of a live server (zone 3); grants by layer; lineage drawn by
  layer.
- Risk analysis of migrations: change categories (cf. Atlas CH301–CH303) weighted by
  table sizes from `system.parts`.
- Reusable GitHub Action / GitLab CI component; template repository.
- Shared config across repositories (`extends:`).
- `protected` visibility level; versions of public objects with deprecation dates.
- Go migrations; pruning migrations older than all environments.
- Resume a failed migration from the failed statement (`install --retry-failed` /
  `--abandon-failed`, cf. chkit) as an alternative to the v0.1 model "re-run from the
  first statement, statements idempotent"; needs care for statements that failed
  half-way on a cluster.
- RMVs in a `Replicated` database of their own next to an Atomic main database: refreshes
  coordinated through Keeper, the RMV on every replica (a dump of any replica restores
  it), no single-replica placement. Probed 2026-11-11 (SERVER_FACTS, "RMVs in a separate
  `Replicated` database"); needs more than one database per project and the `Replicated`
  database accepted by preflight for this case (25.5 needs Keeper feature flags).
- (Optional, developer experience; not speed) Integration tests without `make up`: when
  `MODHOUSE_TEST_DSN` is unset, `chtest` starts the environment itself — the same
  `docker/<topology>/compose.yml` through the `docker compose` CLI (`os/exec`, no Docker
  SDK in `go.mod`), ports read with `docker compose port`, one environment for all the
  packages of a `go test` run (a marker file with a lock and a reference count in the
  temporary directory; the last user stops it, a compose project label and a cleanup
  target remove what a crash leaves). With the variable set (CI, ci-local) nothing
  changes. Preferred over testcontainers (decided 2026-11-12): no Docker SDK and its
  dependencies in the module, one description of the cluster, and testcontainers would
  start an environment per package (`go test` runs packages as separate processes)
  unless its experimental reuse is used; startup is not where the time goes (21 s of an
  environment of ~4.5 min).

---

## Stages to v0.1

Each stage ends with green CI and the listed acceptance criteria.

| # | Stage | Contents | Done when |
|---|---|---|---|
| 0 | Atlas study ✅ | capabilities from documentation → Atlas section of `docs/research/ALTERNATIVES.md` | done 2026-11-02 |
| 1 | Skeleton ✅ | `go.mod`, LICENSE, README (v0.x note), CONTRIBUTING, golangci, import-rules test (`architecture_test.go`, rules of DESIGN.md), Makefile, docker-compose (single; cluster 2 replicas + Keeper), GitHub Actions (lint, unit, integration, e2e matrix: ClickHouse 25.3 LTS / 25.8 LTS / latest × single / cluster), GoReleaser snapshot | CI green on an empty build; `docker compose` brings up both topologies |
| 1a | Behaviour inventory ✅ | every behaviour of the tools ModHouse replaces in the migration workflow mapped to the spec; MISSING items resolved | no MISSING items left — done: all 16 MISSING items of the first pass decided; two decisions left to the consuming project (`adopt.apply_repeatables` of the auto-adopt, per-module or `--across-modules` emergency down) |
| 2 | Core without DB ✅ | `loader`, `graph`, `rules`, `envsub`, `sqlfile` (clean implementation); public types; `Validate` | all static rules with unit tests and `testdata/` negative cases; cases from the inventory covered |
| 3 | State and execution ✅ | `state` (new schema, additive evolution), `goose` adapter, `Topology`, `Engine`: fresh / managed / adopt + preconditions + auto-adopt, repeatables, rollback / reapply (Down, `allow_rollback`), linear order, edited-migration check, dry-run, guards, Keeper lock, `distributed_ddl_queue` check | integration tests on single and cluster: fresh, managed upgrade, adopt, auto-adopt, rollback + reapply, re-run is a no-op; **two concurrent `install` runs on a fresh / adoptable database: exactly one applies, the other waits and exits 0, journal has no duplicate events** done 2026-11-03; the concurrency tests run in cluster topology (the lock needs Keeper). Moved to stage 4 with `internal/ddl`: comparison with `schema.lock` on adopt, auto-verify after install / adopt. `status` with stage 5 |
| 4 | Verify and dump ✅ | `verify` (missing, replicas), `internal/ddl`, `dump`, `diff`, `schema refresh`; from stage 3: `schema.lock` check on adopt, auto-verify | `dump` of an installed example reproduces its `schema/` (modulo formatting); verify detects missing objects and wrong replica placement; `schema refresh` after a new migration makes consistency pass — done 2026-11-03 as library API (`Verify`, `Dump` + `Write`, `Diff`, `RefreshSchema`); the CLI commands, the scratch database and the git ref for `schema refresh` come with stage 5 |
| 5 | Config and CLI ✅ | `config`, `cli`, commands of v0.1 (text / json), exit codes, `new migration`, `migration rebase` | e2e: every v0.1 command on examples, both topologies — done 2026-11-03: `config` (env expansion, precedence, x-*), `cli` with `validate` (`--base-ref`), `plan`, `install`, `adopt`, `rollback`, `reapply`, `verify`, `status` (new `Engine.Status`), `unlock`, `dump`, `diff`, `schema refresh` (`internal/testenv` scratch database, `internal/gitref`), `new migration`, `migration rebase`; e2e on a generated shop project (two modules, every phase kind) in both topologies. `test` and `check consistency` come with the test framework in stage 6; the e2e project becomes `examples/shop` in stage 7 |
| 6 | Test framework ✅ | `modhousetest` (smoke, contracts, scenarios, layer dependencies; formats as in TESTS_FORMAT.md); `internal/testenv`; consistency via `gitref` | example tests pass; a broken migration fails consistency; a layer violation in `testdata/` fails; `test` passes on a schema created by plain SQL without ModHouse state; scenarios refuse without `test_environment` — done 2026-11-04: `modhousetest.Suite` / `Run`, `Consistency` / `RunConsistency`, `ScratchDatabases`; root `Engine.Inventory`, `InstallScratch` (shared with `schema refresh`), `CheckSchemaLock`; CLI `test`, `check consistency`; integration tests on a schema created by plain SQL (layer violations incl. dictGet, parameterised views, MV targets and a private module; the forgotten migration / refresh / stale `schema.lock` cases), e2e in both topologies. Layer dependencies are resolved by ClickHouse (`EXPLAIN QUERY TREE` of `as_select`, `create_table_query`, `loading_dependencies_table`): the `dependencies_table` query of the tool it replaces is reversed (TESTS_FORMAT.md). |
| 7 | Examples ✅ | `shop`, `gotest` | examples pass in this repo's CI — done 2026-11-04: `examples/shop` (modules shop and reports: ReplacingMergeTree, dictionary, view, Kafka source + MV, MV into SummingMergeTree, parameterised view, APPEND RMV on one replica; migrations with Down; contracts and scenarios) written for a cluster and run locally on a **cluster of one** (one container, Keeper in-process; `compose.yml`) — topology stays a property of production, SQL is never rewritten (DESIGN.md, Topology); `schema/` and `schema.lock` generated by `schema refresh`. `examples/gotest`: `config.Load`, scratch database, `InstallScratch`, `CheckSchemaLock`, `modhousetest.Run`, a Go assertion. e2e `TestExampleShop` runs the example unchanged on the two-replica cluster of the matrix and on its own compose (`make test-examples`, CI job `examples`): install, verify, test twice, rollback + install, `check consistency` against the base ref, and the committed `schema.lock` equals a dump on 25.3, 25.8 and latest. Found on the way: inside `ON CLUSTER` DDL (`MODIFY QUERY`) a `dictGet` dictionary name must be qualified (`${CH_DB}.dict`) — for MIGRATION_PLAYBOOK; a non-APPEND RMV into a replicated table is refused by ClickHouse in a non-replicated database; `modhousetest.HTTP.Database` now defaults to the database of `Suite.DB` |
| 8 | Documentation ✅ | README, spec/, CONFIGURATION, MIGRATING, POLICY, MIGRATION_PLAYBOOK | docs reviewed — done 2026-11-04: guides in `docs/guides/` (CONFIGURATION, POLICY, MIGRATION_PLAYBOOK, TESTING, MIGRATING); README quick start, run end to end on a single node; spec/ checked against the code and cleaned of development history (a config example replaced by a neutral Kafka one, checked with `validate`). Every playbook template was run on two replicas of 25.3 and 26.10. Found: `new migration` wrote a header comment containing `+goose`, which goose parses as an annotation, so `install` failed on every new migration (fixed, tested); with `{table}` in the Keeper path, a table recreated with `EXCHANGE TABLES` keeps the path of its old name, and the next table created under that name collides with the live table (`METADATA_MISMATCH`), so the playbook and `examples/shop` use `{uuid}`; `SYSTEM REFRESH VIEW` has no `ON CLUSTER` and works only on the replica of the RMV; `MODIFY REFRESH` must repeat `APPEND`; the Kafka engine does not support `MODIFY SETTING`. Code aligned with the spec: `--format json` on text-only commands is a usage error, `rules.layer_dependencies.enabled: false` drops the layer cases, turning on a v0.2 rule is a config error |
| 9 | Adoption rehearsal ✅ | rehearse validation, fresh install, upgrade, tests, schema refresh, consistency and adoption | rehearsal passed 2026-11-04. Found and fixed: on 25.x `EXPLAIN QUERY TREE` refuses a query that turns the analyzer off itself (the same query is explained by 26.x) — such a layer case is now **skipped** with the reason, the MV target and dictionary dependencies still checked, the query never rewritten (`Case.Skipped`, `SKIP` lines, `N skipped`); adopt refused the whole selection because of an empty module (one with only module.yaml), which could block auto-adopt — an empty module is now adopted along; reading `system.distributed_ddl_queue` failed with Keeper `No node` when old tasks were removed concurrently, because ClickHouse removes old tasks during the read — normal on any long-lived cluster — now retried |
| H0 | Inventory of guesses ✅ | `docs/research/GUESSES.md`: every hard-coded assumption (27 regexes over server output in `internal/ddl`, closed lists in `sqlfile/ddl.go` and `ddl/kind.go`, error codes 48 / 999, alphabetical order, reverse substitution, `insert_quorum` = host count, …) classified as *ask the server* / *config default* / *tested guess*, with the stage that removes it; principle added to DESIGN.md; the details decided for hardening (order rules R1 / R2, naming and files, lock format, global objects) moved from this roadmap into DESIGN.md and spec/, the roadmap keeps one or two lines per decision with links; `TOOLS_SURVEY.md` extended with zifter's and VVVi's clickhouse-migrations (feature comparison) | every guess listed with a target class and stage (starting list of 2026-11-05: 19 problems — SHOW CREATE text hash, regex database prefix, reverse substitution, `[HIDDEN]`, alphabetical / module-by-module order, replicated engine arguments, DDL queue text filter, EXPLAIN text, guessed parameter values, REFRESH / TO regexes, source / sink heuristic, dump header regexes, closed CREATE kinds, closed external engines, closed `ON CLUSTER` verbs, `insert_quorum` = host count, unchecked macros, `replicas: one` per cluster, undetected Replicated database / Cloud — plus kept tested guesses: `.inner` prefix, Keeper code 999); the table is the progress measure of H1–H9 — done 2026-11-05: [GUESSES.md](research/GUESSES.md) lists 32 problems (the starting 19, some split, plus read settings, `dump.replace`, phase directories, unknown engine → table, code 48 skip, other databases dropped, partial cluster macro, apply settings / `SET`, grants) and 6 kept guesses with tests (`.inner`, Keeper 999, deduplication token, KeeperMap strict mode, replica count by hostname, "only MVs fire"); the hardening decisions live in [DESIGN.md](DESIGN.md#the-server-is-the-oracle), spec/ is updated by each stage with what it ships; TOOLS_SURVEY gained the VVVi section and the feature comparison |
| H1 | Server facts on connect ✅ | one `ServerInfo` read per run: version, `system.macros` and `system.clusters` on every replica, `system.settings` (which settings exist), grants; **preflight before anything is applied**: macros used in SQL (`{name}` in engine arguments) exist on every replica, the cluster exists, required grants are present, the database engine is not `Replicated` (refused with a message until that topology exists), Cloud detected → clear refusal of unsupported parts; **pinned session settings** for every catalog read (`print_pretty_type_names = 0`, `show_table_uuid_in_table_create_query_if_not_nil = 0`, `format_display_secrets_in_show_and_select = 0`) and for applies where the setting exists (`allow_materialized_view_with_bad_select = 0`); `insert_quorum` default = replicas of the shard from `system.clusters`; `SET` in a file applies to its following statements (check, fix; cf. VVVi clickhouse-migrations: the last assignment applies to every query of the file); **unfinished DDL found without parsing query text**: today `UnfinishedDDL` filters `system.distributed_ddl_queue` by the substring `" <db>."` in the query (`ddlqueue.go`), so a change of the initiator's formatting hides unfinished tasks and `install` runs over them — identify the tasks by structured columns (`initiator_host`, query id of ModHouse's own runs, or other columns the queue has per version), researched in this stage | a missing macro / grant / cluster fails before the first statement in an integration test; a server profile with the three display settings changed gives the same dump and lock as the default profile — done 2026-11-05: `internal/server` reads the facts once per operation (in cluster topology also `system.macros` / `system.clusters`; the cluster name expanded anywhere, an unknown cluster fails); preflight before the lock (Cloud, Replicated database, macros of engine arguments / `ON CLUSTER` / state engine on every replica, grants via `CHECK GRANT` for the state tables and the CREATE / DROP / INSERT of the run); read settings pinned on `SHOW CREATE` and `create_table_query` (not on every read: a readonly user may only set a value equal to the current one); `allow_materialized_view_with_bad_select = 0` on user SQL where the setting exists; `insert_quorum` default = `system.replicas.total_replicas` of the versions table (the state table replicates over the whole cluster, not per shard); unfinished DDL found by a `log_comment` marker every statement of ModHouse carries (the queue has no database column; its `settings` keep the marker); `SET` in files refused (rule `no_set`) instead of carried — options in "Hardening follow-ups" |
| H2 | Canonical DDL ✅ | the lock stores canonical DDL: `formatQuery` (server-side, pinned settings) + **token-based** normalisation (database prefix removed only from identifiers that resolve to objects of the database, replicated engine arguments, `DEFINER`) instead of the regexes of `normalise.go`; the lock records the server version; a mismatch is reported as a canonical diff, not just "differs" | `normalise.go` regexes gone; a database named like a column (`events`, Nested `events.name`) gives equal canonical DDL in two databases; the committed lock of `examples/shop` matches on every matrix version — done 2026-11-05: `internal/ddl` canonical DDL = server `formatQuery` (read settings pinned) + normalisation on lexer tokens keeping the layout (own-database qualifier removed only before names of objects of the database, also in `'db.name'` literals; dictionary `QUERY` SQL collapsed on tokens; `DB '<db>'`; Keeper path / replica → `'<path>'`, `'<replica>'` while other engine arguments such as the `ReplacingMergeTree` version are compared; `PASSWORD '[HIDDEN]'`; `DEFINER` removed; `default.` no longer stripped); `normalise.go` and `LockHash` removed; `schema.lock` version 2 holds `server_version` and per object `kind` + `ddl` (literal block) with `dump.replace` / `dump.vars` values as `${NAME}`; comparison expands the placeholders with the vars of the environment checked and formats both sides with the live server (an empty prefix compares exactly, a lock of another version is re-formatted — part of H6); adopt, `check consistency` and `diff` report a line diff per object; a version-1 lock no longer stops loading (kept as the module's error, reported where the lock is compared), so `schema refresh` regenerates it; the lock of `examples/shop` written on 25.8 equals a dump on 25.3 and latest |
| H3 | Object graph ✅ | static scanner on the existing lexer (strings / comments skipped, CTE names tracked) over the edges ClickHouse itself collects: MV `TO`, `FROM` / `JOIN` of views and MVs, `dictGet` / `dictHas` / `joinGet` names, `dictionary()`, `Dictionary` / `Buffer` / `Distributed` / `Merge` / `Join` engine arguments, dictionary `CLICKHOUSE(TABLE / QUERY)` source, RMV `DEPENDS ON`, calls of project UDFs; **references the graph cannot see are refused, not skipped**: a non-literal first argument of `dictGet*` / `dictHas` / `joinGet*` / `dictionary()` (the server accepts constant expressions such as `concat('d_', 'a')` or `currentDatabase() || '.d'`, and neither the scanner nor the server records the edge), a regex of `Merge` / `merge()` (the set of tables changes with the schema; neither `system.tables` nor the probe lists the underlying tables), `remote()` / `cluster()` / `remoteSecure()` — `schema refresh` fails at the line with advice (a literal name; or the object declared opaque, then it is an initiator and goes to the tail); the lock records the server version of refresh and `install` warns when the server's major version differs (the graph was proven on another version); **server cross-check** in the scratch database of `schema refresh`: `loading_dependencies_*`, `dependencies_*`, `target_table` where present, and the transitive table set of a `DESCRIBE (SELECT …)` probe from `query_log` — an edge the server sees and the scanner misses fails refresh; **data-flow probe**: one row inserted into every passive table of the scratch database (not into streaming engines), `system.query_views_log` gives each MV that fired with its target and, through `initial_query_id`, the forwarding of `Buffer` / `Distributed` — on every version, where `target_table` exists only from 26.8; an MV the probe shows firing on a table the graph does not have fails refresh; **dictionaries loaded in the scratch database** (`SYSTEM RELOAD DICTIONARY`; `CREATE` does not check the source): a dictionary not `LOADED` fails refresh with its `last_exception`; **RMVs**: listed from `system.view_refreshes`, their first refresh in the scratch database must succeed (`exception` empty; `SYSTEM WAIT VIEW`, available on every supported release); facts per object: what it writes into, which table it fires on (`Distributed` / `Buffer` forward to their destination; self-references ignored); **class** passive / trigger / initiator (`passive_engines` config default, unknown = initiator, RMVs from `system.view_refreshes`, repeatables with `INSERT`); **R2 check of cycles** (error with advice, warning for an unknown engine or between triggers); every edge with its reason; `plan --explain`; layer tests use the same graph (`EXPLAIN QUERY TREE` and the code-48 skip removed) | graph of `examples/shop` equals the server's on every matrix version; a fixture with an analyzer-off view is checked, not skipped; a view over a view, a dictionary over a view and a JOIN in an MV are ordered correctly; in the streaming tests RMVs and Kafka MVs are classified initiators, every other MV a trigger; an MV over a `MaterializedPostgreSQL` table and an MV over an RMV without `TO` fail refresh with advice; a test pins "only MVs fire on insert, only Distributed / Buffer forward" on every matrix version; `dictGet(concat('d_', 'a'), …)`, a `Merge` regex and `remote()` fail refresh at their line, on every matrix version; the data-flow probe reproduces every trigger edge of the graph on every matrix version; a dictionary with a broken `QUERY` source and an RMV whose query fails make refresh fail with the server's error — done 2026-11-06: `sqlfile.ScanRefs` (lexer scan of the DDL the server prints; `IN (t)` as printed; QUERY of a dictionary source scanned as SQL) → `ddl.Graph` (references per object with kind, `fires_on` from `dependencies_*`, external `db.name`, missing names); `schema refresh` proves it before the dump (`GraphError`, problems at the line of the schema file): refusals, `Check` against `loading_dependencies_*` / `dependencies_*` / `target_table`, a `DESCRIBE` probe through `query_log`, a data-flow probe through `query_views_log` (never into a table whose flow writes into or reads from an external engine or another database: a producer MV into Kafka would send the row), `SYSTEM RELOAD DICTIONARY` of local sources, `SYSTEM WAIT VIEW` (REFRESH first for `EMPTY`, read from the file: the server does not store it); classes and R2 cycles (`ddl.Classes`, `Cycles`; `graph.passive_engines` / `streaming_engines` / `opaque`); `schema.lock` version 3 with `class` and `after`; `plan --explain`; preflight checks referenced objects of other databases; `install` warns on a lock of another major version; layer tests on the graph (`EXPLAIN QUERY TREE`, guessed parameters and the code-48 skip removed). The MV over `MaterializedPostgreSQL` is a unit test (an integration test needs a PostgreSQL server). Tests cover refresh failures of bare parameterised-view calls and dictionary queries that need qualified table names. Also: Keeper retries of the DDL-queue read raised to 10 (failed under the churn of scratch installs) |
| H4 | Layout without phases ✅ | `schema/` flat or with free subfolders; object kind (table, view, mv, rmv, dict, function, other), engine and class determined by the server during `schema refresh` and recorded in the lock; policies by selectors on kind / engine (defaults as decided above; policies never define order), tags propagating along references, tags per folder (`groups:`, folders without an entry are navigation only); naming and files as decided above (identity = namespace + name, lock with `kind` / `file` / `after` / `ddl`, non-portable names, case-only and state-table collisions refused, optional `naming:` rule); **unknown `CREATE` kinds** (incl. `WINDOW VIEW` / `LIVE VIEW` where they still exist) as opaque objects, initiators unless declared passive; **`on_cluster` rule without closed guesses**: the verbs that accept `ON CLUSTER` (today `IsDDL`: CREATE, ALTER, DROP, RENAME, TRUNCATE, EXCHANGE, ATTACH, DETACH — missing `OPTIMIZE`, `DELETE`, `UNDROP`, …) pinned by a test against every matrix version, `ON CLUSTER` found by the lexer instead of the "before the first `AS` or `(`" heuristic; bootstrap order "C": modules in `depends_on` order, inside a module passive objects then triggers in R1 order, then one tail of the initiators of every module (and what references them) and the writing repeatables; ties by name; a module counts as installed once its tail part is done, a failure before the tail leaves nothing flowing and a re-run completes it; `validate` refuses a schema file missing from the lock ("run schema refresh") and a lock entry without a file; `phases`, `phase_dirs`, `dump.phase_map` removed; `replicas: one` means one replica **per shard**; `--skip-tag` on kind and folder tags | `examples/shop` and the e2e projects migrated (flat); a new file without refresh fails `validate` with the hint; skipping `external` drops the Kafka tables and the MVs over them without tagging the MVs; an unknown `CREATE` kind is ordered and installed, not rejected; fresh install in lock order passes on every matrix version with `allow_materialized_view_with_bad_select = 0`; **backlog data test**: backlog in the raw tables and Kafka topics before a fresh install, after it the aggregates and the produced topics are complete; `plan --explain` names the reason of every position; **partial `ON CLUSTER` test** on the cluster of two: ch2 stopped (a) during the triggers, (b) during the tail — the run fails, nothing in the tail starts on any replica before every trigger exists on every replica, a re-run after ch2 is back completes the install, and the data test passes — **H4a done 2026-11-06**: `schema/` recursive without phases (loader, `phase_dirs` / `phases` / `dump.phase_map` removed); kinds `table` / `view` / `mv` / `rmv` / `dict` / `other` from the server (`ddl.KindOf`), from the source before a refresh (`sqlfile.Source`); policies by kind / engine added to the defaults (`rmv`: one replica, no `on_cluster`; streaming engines: `external`), folder `groups`, tags propagating along `after`; `schema.lock` version 4 with `file`, rule `schema_lock` (every schema file in the lock, every entry with a file; "run modhouse schema refresh"); order C (`bootstrapOrder`: per module passive then triggers by R1, one tail of initiators and what references them, then writing repeatables; version 0 after the tail, migrations recorded with the module); the scratch install of refresh orders by the references of the files (`sourceOrder`), the proof checks it; dump keeps files where they are, new objects at the root; `plan --explain` gives each object's position and reason, `plan` shows the tail; examples/shop (`kafka/` folder) and the e2e projects flat, locks regenerated; Left: naming and files rules, unknown `CREATE` kinds as opaque objects, `on_cluster` without closed guesses, `replicas: one` per shard (H4b); the backlog data test and the partial `ON CLUSTER` test (H4c). Follow-up 2026-11-07: `schema refresh` fails on an MV that reads objects of the database but fires on none; examples/shop names carry their kind (`v_`, `mv_`, `rmv_`, `dict_`, `kafka_`), recommended in POLICY.md, not required; a literal equal to the database name inside a dictionary query (`WHERE database = ''db''` of an `INVALIDATE_QUERY`) is written as `${database_var}` by dump and as `'<db>'` in canonical DDL. **H4b done 2026-11-07**: naming and files — `unique_object_names` refuses a name declared by two files of a module, names differing only in case and the name of a state table; `file_object_name` and `dump` refuse names that cannot be file names (`/`, `\`, `:`, `*`, `?`, `"`, `<`, `>`, `|`, control characters, spaces, a leading dot, longer than 255 bytes with `.sql`); optional rule `naming` (`naming: {kind: pattern}` in modhouse.yaml, after the module prefix; on in examples/shop); unknown `CREATE` kinds — `ParseCreateOf` recognises `CREATE <kind words> [IF NOT EXISTS] <name>` by the name of the file, kind `other`, an initiator in the tail (`LIVE VIEW` installed where the server has it), a `CREATE` that leaves nothing in `system.tables` (function, global object) fails refresh; the dump header (`OR REPLACE` / `IF NOT EXISTS` / `ON CLUSTER`) found by the lexer instead of three regexes over kinds; `on_cluster` — `OnClusterVerbs` (adds `OPTIMIZE`, `DELETE`, `UPDATE`, `UNDROP`, `SYSTEM`, `GRANT`, `REVOKE`, `KILL`, `BACKUP`, `RESTORE`) pinned by `formatQuery` on every matrix version, `ON CLUSTER <name>` found on tokens before the query of the statement; `replicas: one` is one replica of every shard (shard of a replica: its `is_local` row of `system.clusters`; docker/cluster has the same two servers also as two shards, `modhouse_shards`). **H4c done 2026-11-07**: **backlog data test**: the messages of the scenario fixtures produced before a fresh install (run A) and after it (run B), then every raw table complete and every RMV refreshed twice — each table (distinct rows without `DateTime` columns) and each produced topic (distinct keys) equal in A and B; a control step (the module of the streams installed alone and its backlog consumed before the others) must and does differ, so the test sees a loss; **partial `ON CLUSTER`** — `TestPartialOnCluster` in ModHouse (`make test-fault`, after the other integration tests of the cluster environments: it stops ch2). The data test found a dump defect: the own-database qualifier of a parameterised-view call (`${CH_DB}.pv(` in an RMV) was stripped, so the refreshed file never refreshes on 25.5 (the graph proof had refreshed the source file) — the dump keeps it as `${database_var}.pv(`; verbatim files of unchanged objects (H5) remove the class of such defects |
| H5 | `schema refresh` without guesses ✅ | for each object: if the canonical DDL of the file expanded with the refresh values equals the dumped one, the file is kept verbatim (placeholders, comments, formatting); otherwise it is rewritten from a dump of a scratch install that used **sentinel values** (`__modhouse_<NAME>__`) for string vars, mapped back unambiguously; a non-string var in a changed object written as its value with an error pointing at the line; `[HIDDEN]` secrets compared as equal and never written; `dump.vars` and most `dump.replace` rules removed (guide: secrets in named collections) | refresh of the same schema with empty / equal prefix values produces the same files; an unchanged module gives an empty git diff — **H5 done 2026-11-07** (decisions of the user): "unchanged" = the canonical DDL after the scratch install equals the lock entry expanded with the refresh values (comparing the file with the dump would mark nearly every table changed: `SHOW CREATE` adds `index_granularity`, view columns); file and entry kept verbatim; changed objects from a second scratch install (`WithScratch`, the CLI creates it) with sentinels `__modhouse_<NAME>_end__` in string literals, only when something changed and the sources have variables (one install with sentinels would break the H3 probes: a sentinel dictionary user fails authentication); a variable outside literals and `PASSWORD` bound to the sources of the object (its file, the statements creating it by name or altering it; verified by value), `EMPTY` of an RMV likewise; without a source of its own the line is listed to restore (exit 2 after writing), rule `hidden_password` refuses `'[HIDDEN]'`; `dump.vars`, `ReverseVars`, `ErrHiddenPassword` removed, `dump.replace` kept for rare cases; examples/shop e2e: refresh keeps every file and the lock byte for byte on every matrix version (a refresh that keeps every entry keeps `server_version`) |
| H6 | Comparison without scratch databases on production ✅ | `adopt` (production: no `CREATE DATABASE`) compares the canonical DDL (H2) of the live objects with the lock, reports per-object diffs; a lock written on another server version is re-canonicalised with the live server's `formatQuery` first; `check consistency` (CI) keeps comparing two scratch databases rendered by the same server | adopt of a database created on 25.5 against a lock written on 26.10 passes without creating anything; a real difference (column type) is still reported — **H6 done 2026-11-07**: adopt never created a scratch database (since H2); the gap was in canonical DDL. The fixture of the new cross-version test found three defects — a parameterised-view call `` `db.pv`( `` (25.8+) kept the scratch database in the lock, the database argument of `Distributed` / `Buffer` / `Merge` likewise, and 26.x keeps parentheses 25.x drops — fixed in `Normalise` and by `Canonicalizer.Same` (texts equal except parentheses + equal `EXPLAIN AST` of the live server), used by adopt, refresh (unchanged objects) and `diff` / consistency. User's decisions: an object the server changes at `CREATE` per release (26.10: `allow_experimental_analyzer = 0` → `true`) is a real difference; the test is `make test-cross` (CI job `cross`: single servers of 25.5, 26.3, 26.8, 26.10, the lock written on each adopted on each, plus a changed column type reported; nightly 25.5 25.8 26.9 and 25.5 26.10 head); committed per-release lock fixtures were considered and not taken (v0.2 follow-ups) |
| H9 | Antifragility test bed ✅ | version matrix per the policy above + nightly `head`; server-config matrix (display settings, `compatibility`, `flatten_nested`, `dictionaries_lazy_load = 0`); mutation tests on the source (random keyword case, database names equal to words of the schema, empty / equal / quote-containing var values); **foreign schemas corpus**: open-source ClickHouse schemas searched in public repositories and picked to cover different data models and flows (candidates: product analytics — PostHog, Plausible; observability — SigNoz, Uptrace; LLM tracing — Langfuse; event pipelines — Sentry Snuba; the example datasets of the ClickHouse docs), so that between them they have Kafka → MV pipelines, refreshable views, dictionaries, Replacing / Collapsing / Aggregating engines, Distributed tables, TTL and projections; each licence checked, fetched at a pinned commit by a script, not vendored; a coverage table in `docs/research/` (schema → kinds of objects and flows); each converted to ModHouse modules by `dump` and put through install / refresh / consistency / adopt, so that ModHouse is shown not to break on schemas it was not written for; README names the safe fresh install of streaming pipelines (flows start only when everything is built; no surveyed tool does it — they order objects only for `CREATE` to succeed) as a differentiator, with the scenario "an environment connected to live flows" | every corpus schema installs, refreshes to an empty diff, passes consistency and adopt on every matrix version (a failure is fixed in ModHouse or recorded as a limitation with its reason); the coverage table has no kind of object or flow of DESIGN.md that no corpus schema exercises without a reason; GUESSES.md has no unclassified entry — **done 2026-11-08**: version matrix and nightly `head` (since 2026-11-06); **server-config matrix** `docker/odd` (25.5 cluster) and `docker/eager` (26.10 single), jobs `server-config` of CI, `CI_CONFIGS` of ci-local — found the quoting of identifiers of the profile (database name left in the dump), `data_type_default_nullable` breaking the state tables, the flush of a `Buffer` logged only by the server's default profile, `dictionaries_lazy_load = 0` breaking the sentinel install (user's decision: refuse, `ErrEagerDictionaries`); **mutation tests** (keywords in random case decided by `formatQuery`, databases named like words of the schema, variable values with quotes) — found the dump turning any literal equal to the database name into `${CH_DB}` and values not escaped in literals (user's decision: escape, once per level of literals); **foreign schemas corpus** of five schemas ([CORPUS.md](research/CORPUS.md): Langfuse single and clustered, Highlight, Plausible, Umami, Trench; candidates by an agent's research of 13 projects; `make test-corpus` in every environment) — found `${CH_DB}.name` not recognised as a name; refreshable views, Distributed and parameterised views have no plain-SQL schema among the candidates and stay covered by the zoo of the cross-version test; probes flush only `query_log` / `query_views_log` (a busy server stalls on `trace_log`); CI ran no `test-fault` before, now on every cluster job; GUESSES 42–49 and K10 added, K1–K9 closed, no `open` row; README section "A fresh install that loses no data"; ci-local port offsets start at 10 (a `make up` beside it no longer collides) |
| H10 | Fixes from the ClickHouse source ✅ | from the research of 2026-11-08/09 ([SERVER_FACTS.md](research/SERVER_FACTS.md), section 7; each fix with a probe on the matrix first): **(A1) lock:** the stale-row delete, the heartbeat and the release of the KeeperMap lock (`internal/state/lock.go`) run with `keeper_map_strict_mode = 1`, a version conflict is "lock lost"; below 26.8 (a strict `DELETE` not fully atomic) a protection decided after the probe; **(A2) replicas:** statements `ON CLUSTER` on `Replicated*` tables run with `alter_sync = 2` and `mutations_sync = 2` ("finished on all hosts" means every replica has the change); **(A3) lexer:** `//` is a comment to the end of the line (`sqlfile`), with the release that first accepts it checked; **(A4) hidden secrets:** a string literal with `[HIDDEN]` in the canonical comparison matches a literal equal to it with each `[HIDDEN]` as a wildcard (Kafka SASL, URL credentials, s3, JDBC / NATS, HTTP dictionary headers, setting values), not only `PASSWORD '…'`; **(A5) nullable:** `check consistency` and DESIGN "Facts the design rests on" know that before 26.10 `ALTER ADD / MODIFY COLUMN` ignores `data_type_default_nullable` (and before 26.6 `NOT NULL` under `ON CLUSTER`): the difference named as a server fact, not a broken migration; **(A6) MV re-created under its name:** a repro of bug #86413 on 25.5 vs 25.8.2+; if it reproduces, a rule against `DROP` + `CREATE` of an MV with the same name in one run below the fixed releases (or `SYNC` required), the check "MV that fires on no table" kept there; **proof of order:** the scratch database of `schema refresh` dropped in reverse lock order with `check_referential_table_dependencies = 1` — a code 630 is an edge the lock lacks; **the `odd` profile** gains `add_minmax_index_for_numeric_columns = 1`, `data_type_default_nullable = 1` (a separate configuration if the test schemas need it) and a `<merge_tree>` section with a seeded random `default_compression_codec`; **cleanup:** the items of H10 in "Cleanup in the remaining steps" below the table. Docs: SERVER_FACTS (addendum with the probes), DESIGN "Facts the design rests on", GUESSES | a test per fix (two contenders racing for a stale lock; a column added on the cluster read on replica 2 right after the migration; `// don't; ok` in a migration; a Kafka table with SASL and an s3 / url object adopted across 25.5 → 26.10; consistency on the nullable profile; the MV repro and its rule); the proof of order passes on the zoo, the corpus and examples/shop; the cleanup items of H10 done, `rules: {hidden_password: {enabled: false}}` and an unknown key under a rule tested; ci-local green |
| H11 | Refresh by provenance, no sentinels ✅ | (decided 2026-11-08) the placeholders of a refreshed file come from the text that defined the object, never from the values found in the server's output. A static pass of the lexer over `schema/` of the base and the migrations in order finds, per object, its **last definition**: **(a)** untouched since the base — the base file verbatim (as today); **(b)** the last definition is a full `CREATE` / `CREATE OR REPLACE` (after a `DROP`), followed only by `RENAME` (and `EXCHANGE`) — the file is **that statement of the migration**: placeholders, comments, statement-level `SETTINGS` kept, the object name changed to the final one, `IF NOT EXISTS` added where the rule `idempotent_ddl` needs it; **(c)** `ALTER`s after the last definition, `CREATE … AS other`, `CREATE … AS SELECT` — dumped as today when no statement of its history has a placeholder; **refused with a placeholder** (exit 2: "redefine the object with a full CREATE in a migration"), and a static rule in `validate` (`alter_of_templated_object`) finds it before refresh. The head file is kept when its canonical DDL equals the result (as today). The replay runs with the **real test values** (no sentinels); the **proof**: the written `schema/` is installed into a second scratch database with the same values and compared with the replay (`diff`), a difference fails naming the object. Removed: the sentinel install and format, bindings and the restore list of refresh, `ErrEagerDictionaries` (dictionaries load with their real credentials), the limits of `[HIDDEN]`, empty or equal values, non-string variables (`${KAFKA_NUM_CONSUMERS}`) and `'${VAR}'` the server parses. `dump` uses the same provenance when the migrations are given; `dump` of a live database without them keeps the database-name literals only. Composing `ALTER`s into the slots of a definition (setting, query, column, TTL, comment taken from their last writer) is v0.2 if asked for. **From the review of 2026-11-08:** the transform of a dumped file (case (c), `dump` of a live database) strips the database by the token rules of `Normalise` (an identifier resolving to an object of the database), no more regexes over the text (`stripDB`, `rewriteLiteral` qualifiers, `replicatedRe` in `internal/ddl/dump.go`; GUESSES #3 was done for the comparison only); project regexes `dump.replace` (config `Replace`, `ddl.Replace`) removed from refresh and kept for `dump` without history only, deprecated (GUESSES #10). **From the ClickHouse source (2026-11-09, SERVER_FACTS, "What the source says about the text of DDL"):** the canonical DDL of the lock from `formatQuerySingleLine` (the only form whose format → parse → format the server asserts); names written backquoted after token edits and quoted again by `formatQuery` (the `bareName` regex of `canonical.go` would unquote `values`, `from`); the split of the static pass checked by `formatQueryOrNull` per statement in tests; `RESTORE DATABASE a AS b` as an oracle of the token rules of the dump transform on the corpus (where it covers the case). Docs: DESIGN "Schema refresh", spec CLI `schema refresh` / `dump`, MODULE_FORMAT, GUESSES (reverse substitution closed) | adoption rehearsal green with no restore and no sentinel (every templated object there is redefined by a full `CREATE` or `RENAME`); refresh passes on the eager configuration; tests: `RENAME` after `CREATE`, a numeric variable, values equal to identifiers or empty, the refusal of (c) and its rule, the proof failing on a wrong file, a database named like a table alias of a JOIN (`alias.col` kept by dump); no regex over server output left in `internal/ddl/dump.go`; the cleanup items of H11 done (no sentinel, binding or restore code left); corpus green; ci-local green |
| H11a | Placeholders of the lock by position, not by value ✅ | (decided 2026-11-09 after H11) H11 finds the place of a placeholder in the lock entry by the value of the variable, so two literals of one object with the same value are refused: `kafka_topic_list = '${TOPIC_PREFIX}orders'` and `kafka_group_name = '${GROUP_PREFIX}orders'` with both prefixes empty in CI give `'orders'` twice — an ordinary schema refused for the values of an environment, a limit the user cannot be told without explaining ModHouse. Instead, by position: the server formats the defining statement (`formatQuery`, nothing installed) twice — with the real values and with a distinct marker for each placeholder (only formatted, never installed: no dictionary load, no parsing of the value, none of the problems of the sentinels of H5); the two texts have the same tokens, so every literal of the first has its placeholder. That text is aligned with the canonical DDL of the object (the same formatter prints `SHOW CREATE`: same order of clauses and literals) by the longest common subsequence of tokens, which skips what `SHOW CREATE` adds (defaults, the columns of a view); equal values are told apart by their position. Refused only when the server shows a literal with the value of a placeholder where the statement writes none (`TemplateError`, rare). The guess left — the server prints a stored definition in the order of its formatter — is a test on the matrix (GUESSES). `ddl.Template` replaced (~100–150 lines); `TestTemplate`, `TestVarValues` (a value equal to another variable accepted, the lock the same as with distinct values), `TestRefreshFromHistory` (empty prefixes with equal suffixes) | equal and empty values of variables in one object refresh to the same files and lock as distinct ones; the refusal of equal values removed from docs (CLI `schema refresh`, guide CONFIGURATION, DESIGN, GUESSES #58); adoption rehearsal green; ci-local green. **Outcome:** `internal/ddl/template.go` — `Mark` replaces each string literal with a placeholder and each setting `name = ${VAR}` by a marker (`'modhouse_placeholder_N'`, a number for a setting), the rest expanded; the server canonicalises it once (the text with the real values is not needed: a marker matches a token of the entry that shows its value); `Marked.Place` aligns it with the entry (Myers, `align`), a literal with the value of a placeholder left unmatched is the only refusal; adoption rehearsal all 14 steps green; ci-local green (run with `CI_JOBS=4`: the first run timed out on the clusters under a load of the machine, the same environment alone passed in 375 s) |
| H12 | Three check zones, `modhouse check` ✅ | the checks split by who runs them and why (decided 2026-11-08). **(1) Library CI** (this repository): ModHouse against ClickHouse on many schemas — unit, integration, fault, cross-version, server-config matrix, mutation tests, corpus; nothing in it depends on a user's schema. **(2) Project CI** (every pull request of a project): its migrations and data model — new command **`modhouse check [selection] --base-ref REF [--skip-tag T] [--format text|json]`**: `validate --base-ref` → install into a scratch database → `test` → `check consistency`, in that order, one exit code (the worst step), one report with a section per step, the steps after a failed one reported as not run; the subcommands stay; `modhousetest.RunProject` is the same from `go test`. **(3) Before a deploy and on production**, read-only: `plan` / `plan --adopt`, `test --no-scenarios`, `verify`. **Bridge:** the library CI runs zone 2 exactly as a user does — `modhouse check` on `examples/shop` (the job no longer goes through a Go test only); every check of zones 2 and 3 is exercised there. **Library CI split:** jobs named by zone (`library: …`, `project: shop`), Makefile targets `ci-library` and `ci-project` (`ci-local` = both). **Docs:** DESIGN section "Check zones" (the rule of the boundary: depends on the user's schema → zone 2 or 3; checks ModHouse against the server across schemas → zone 1; the invariant of the bridge); spec CLI `check`; TESTING.md split into project CI and before-deploy checks, with the recommendation to run zone 2 on the production version and on the target version of an upgrade (the corpus found schemas a newer release refuses: umami on 26.8); CONTRIBUTING: every job of zone 1, what it guards, PR or nightly. **From the ClickHouse source (SERVER_FACTS, "What the source says about releases and tests"):** the errors of a step explained by code — 344 (a feature gate, the setting named), 115 (a setting of a newer release), 452 / 472 (constraints, `allow_feature_tier`), 225, 489, 717, 56 / 336; the settings a scratch install needed (`changed` with `tier` other than Production) listed in the report; `clickhouse-local` as an optional pre-step without a server considered (Replicated engines and `ON CLUSTER` stay with the server) | `modhouse check` passes on `examples/shop` (both topologies) and fails, with the failed step named, on a broken migration, an unrefreshed lock and a failing contract; the CI pipeline of TESTING.md is `modhouse check`; the jobs and Makefile targets are split by zone; the cleanup items of H12 done; ci-local green. **Outcome:** `modhousetest.Project` (validate with `BaseFS` → real `Install` via `Engine.ForScratch` into one scratch database → the tests there → Consistency; statuses ok / not_run / failed / error, exit 1 for error, 2 for failed) behind `modhouse check` and `RunProject`; `server.Explain` hints by code (56, 115, 225, 336, 344, 452, 472, 489, 717) printed by every command; the install step lists the changed settings not of tier Production; e2e: check fails at consistency before the refresh, at test on a failing contract, with error at consistency on a broken migration, and passes after the refresh; `make test-examples-run` runs `modhouse check` on examples/shop; cleanup: one scratch factory `config.Config.ScratchDatabases` (`modhousetest.ScratchDatabases` and `testenv.Env.Allowed` removed), the base revision only through `BaseFS` (`RefreshSchemas` / `InstallScratch` take run options; `BaseFS` does not reach the rules of the inner installs), `Report.subtests` / `ConsistencyReport.subtests` shared by `Run`, `RunConsistency` and `RunProject`; ci-local green (`CI_JOBS=4`; odd 25.5 cluster needed a rerun after Keeper's "No node" on reading `system.distributed_ddl_queue` outlasted the 10 retries under a load of 15) |
| H13a | Data safety: a backlog in a stream (before the release) ✅ | decided 2026-11-10 (H13 split in two): a check of ModHouse (zone 1), not of a user's model — order C is proven once here, a project gets the guarantee and the static rule. **(1) The backlog test without a broker:** the source is FileLog over JSONEachRow files the test writes into `user_files` (a lazy streaming engine with the readiness rule of Kafka; the replicas of the cluster topology share `user_files`); a Kafka broker is not added to the test bed (one more container in every environment for facts of Kafka order C does not use); a pipeline in two modules (stream → raw → MV into an aggregate, an RMV over raw), the backlog written before a fresh install (B) and after it (A), every table compared (rows as text, aggregate states finalized, merging engines `FINAL`, sorted; readiness by the rows of raw, the RMV by `SYSTEM REFRESH VIEW` + `SYSTEM WAIT VIEW`); a control installs the module of the stream first and must differ. **(2) Several views of one stream** (found by reasoning on the tail, reproduced on 25.5): the stream reads as soon as its first view is ready, the later ones miss the backlog, and a view dropped and re-created by a migration misses what its siblings consume — rule **`one_view_per_stream`** (validate; on by default, turned off in `rules:`) refuses it with the reason and the advice (one view into a table, the others attached to that table; a *gate* view that holds the stream considered, v0.2). **(3) Facts of the server** (`TestStreamFacts`): a later view misses what the stream read; a view without its target holds the stream; it fails every insert into its source (code 60); `EXCHANGE` / `CREATE OR REPLACE TABLE` keep the views at the name, `RENAME` does not — up to 26.3 the views stay with the name, on 26.10 neither table fires them (silent loss): rule **`rename_of_view_source`** (added on the user's request, 2026-11-10; `validate --base-ref`) refuses a `RENAME TABLE` of a table views fire on in a new migration, with the reason and the advice (`EXCHANGE TABLES`, `CREATE OR REPLACE TABLE`). Out of H13: `SYSTEM PAUSE` (Kafka, 26.7+) and `system.kafka_consumers` | the backlog test and its control pass on both topologies of the PR matrix; the rules refuse a stream with several views and a `RENAME` of a view source with their reason; the facts hold on every release of the matrix; playbook (one view per stream, order of drops, no `RENAME` of a source), DESIGN (Order), SERVER_FACTS updated; ci-local green. **Outcome:** `flow_integration_test.go` — `TestBacklog` (A: data after the install, B: the backlog before it, equal on both topologies of every release; the control differs in the aggregate: 7 rows against 0) and `TestStreamFacts` (four facts, RENAME logged per release); rules `one_view_per_stream` (schema.lock `fires_on` edges, `Context.Streaming` from `graph.streaming_engines`) and `rename_of_view_source` (`sqlfile.RenamedTables`, new scripts since the base ref); `docker/cluster` shares a `user_files` volume between the replicas; no schema of the adoption rehearsal, the corpus or the examples is refused; ci-local green on the first run (`CI_JOBS=4`, 24 min) |
| H13b | Data safety: equivalence of installs (before the release) ✅ | from the review of 2026-11-08: the same fixtures inserted into A (the schema's own tool) and B (ModHouse's fresh install) of every corpus schema, every table compared with the comparison of H13a (order-sensitive functions — `any`, `groupArray`, ties of `argMax` — excluded, floats rounded); `POPULATE` of an MV without `TO` (Highlight) reported as a known difference of a fresh install. Also: consistency from the middle of a history (base = migration N/2) | (2) finds no difference except those listed; the corpus job stays a separate CI job if it doubles the time of an environment; ci-local green. **Outcome** (decided 2026-11-11: option C, a fixed and a random cut, known differences with their reason): `modhouse.Diff` also compares the tables each view fires on (`system.tables.dependencies_table`, `FiresDiff`; `diff`, `check consistency` and `modhouse check` report it); the corpus (steps 7 and 8, `corpus_data_integration_test.go`) fills every root of A and B with `generateRandom` rows (seed of the table name; `is_deleted` of a ReplacingMergeTree 0/1; merges and TTL merges stopped; both take the rows or both refuse them), refreshes RMVs and dictionaries and compares every object holding data; a control with the views on the roots detached must differ; the only difference is Plausible's `schema_migrations` (rows a migration inserts are not in a fresh install: DESIGN, Limits); consistency from migration N/2 passes on Langfuse (both), Highlight and Trench, the nightly run takes a random cut (`MODHOUSE_CORPUS_RANDOM_CUT=1`). The corpus became more than the rest of an environment (single 53 → ~190 s alone, ~16 min under ci-local): its own job `library: corpus (version, topology)`, ci-local `CI_CORPUS` (26.3, 26.10 × both), `-timeout 45m`. Found on the way: on 25.5 `system.distributed_ddl_queue` fails with Keeper `No node` while old tasks are removed (minutes under load) — `state.UnfinishedDDL` reads the queue in Keeper through `system.zookeeper` (entries marked for the database, `hosts` minus `finished/`), `topology.ddl_queue_path` (default `/clickhouse/task_queue/ddl`, a missing path an error), Keeper retries by time (a minute); SERVER_FACTS addendum 2026-11-11. ci-local green (`CI_JOBS=4`, 16 environments) |
| H14 | Corpus depth: shards, every kind (after the release) | the rest of the coverage gaps of H9 ([CORPUS.md](research/CORPUS.md), "Coverage"). **(a) ClickHouse's own tests as a corpus:** `tests/queries/0_stateless/*.sql` of ClickHouse/ClickHouse (Apache-2.0) at a pinned commit, filtered to files that create refreshable views, Distributed / Buffer / Merge tables, parameterised views, dictionaries with several source kinds, S3Queue, and that expect no error; each kept file is one schema of the corpus (the steps of `TestCorpus`), a list of the files kept and the reason for each excluded one. **(b) Schemas generated by their own migrator:** PostHog or Sentry Snuba (Kafka, Distributed over Replicated, many MVs) installed by its own tool in Docker on a cluster of **2 shards × 2 replicas** (the topology of v0.2), then `dump` of the live database instead of SQL files; inserts through Distributed read back on both shards. Begin with the separate [public schema bootstrap pilot](#public-schema-bootstrap-pilot-h14b) using the upstream migrator and snapshot/upgrade proof; the 2×2 corpus expansion remains H14's later goal. Also: the corpus across releases (lock written on 26.10, adopt on 25.5). **From the ClickHouse source (SERVER_FACTS, "What the source says about releases and tests"):** the selection of (a) — about 348 `.sql` files after excluding `.sh`, `.sql.j2` and the tags `zookeeper`, `shard`, `distributed`, `stateful`, `replica`, `no-fasttest`, `use-rocksdb`; trailing `DROP`s cut, `SET` replayed, `-- { serverError }` statements stripped, the test clusters of `tests/config` added; the `CREATE`s newer releases refuse (empty `ORDER BY` of Replacing, `SOURCE(LIBRARY)`, `WINDOW VIEW`, duplicate `CONSTRAINT` names, …) as cases of a lock written on 25.5 and installed on 26.10 | every gap of the coverage table of CORPUS.md is exercised by a corpus schema or listed with its reason; (b) passes on the 2×2 cluster |
| H15 | DWH layers and model checks (before the release) ✅ | decided 2026-11-15 ([DWH_LAYERS.md](research/DWH_LAYERS.md)): names promise a layer and a shape, CI checks the promise; **the server is the oracle**: every rule reads `schema.lock` and the config, never SQL text; a fact a rule needs is recorded into the lock by refresh from the server. **(0) Edges confirmed by the server:** refresh also checks scan ⊆ server (each scanned edge of a view / MV in its `DESCRIBE` `query_log.tables`, dictionary edges in `loading_dependencies_*`, `fires_on` / `to` in `dependencies_*` / `target_table`), the lock marks confirmed edges, layer rules use only them (unrecorded kinds of edges skipped with a warning, GUESSES). **(1) Layers by prefix:** `layers: {standard, order, prefixes, reads, require, public, external}` in modhouse.yaml, `layer:` in module.yaml; name composition `[module__][kind prefix][layer prefix]entity` (kind first: `v_stg_orders`, `mv_fct_orders`, `dict_dim_customers`); roles from the server: `source` (streaming / integration engines, dictionaries with outside sources, table functions, other databases), `sink` (a `TO` target with such an engine), pass-through (`Null`, `Buffer`); the layer of an object by role, prefix, module; MVs take their target's; rule `layer_order` on confirmed edges (incl. RMV `DEPENDS ON`), allowed reads by `order` or per layer `reads`, own target ignored; standard `recommended`. **(2) Model checks**, built in, off by default, parameters env-expandable: `aggregate_target` (lock fact `aggregates` from `EXPLAIN AST` and `system.functions`), `stream_consumed`, `raw_single_writer`, `single_writer`, `forbidden_names`, `unread_objects`, `public_contract` (`check --base-ref`: columns of public objects from `system.columns` of both scratch installs; a marked migration may break), `raw_retention` (TTL), `stream_errors` (`kafka_handle_error_mode`), `public_documented` (`COMMENT`), `public_tested`. Folders / tags and databases as layers, more standards, shape promises, superseded versions, writes of migrations across layers, actual reads and grants by layer, the `_local` / Distributed pair, lineage: Later | no rule reads SQL text: scan ⊆ server checked by refresh, confirmed edges marked, new lock facts (`aggregates`, comments, dictionary source, table functions) in the lock spec and GUESSES with tests on the matrix; config, roles and rules documented (CONFIG, MODULE_FORMAT, DESIGN, POLICY); golden tests per rule with the pitfalls of a data model (subquery `GROUP BY`, self-reading writers, sinks, `Null` fan-out, CTE names), integration tests for the facts and `public_contract`; examples/shop on `layers`; ci-local green **Outcome** (2026-11-15; the choices of the implementation in [DWH_LAYERS.md](research/DWH_LAYERS.md#decisions-for-v01-h15)): `schema.lock` version 5 lists the references the server did not confirm in `unconfirmed` (refresh confirms them by `DESCRIBE` → `query_log.tables`, `dependencies_*`, `loading_dependencies_*`, `target_table` and the `view_target` of the data-flow probe; a scanned reference the `DESCRIBE` does not read is a warning of refresh), records `table_functions` (`used_table_functions`) and `aggregates` (the server's `as_select`, its aggregate functions and combinators; `EXPLAIN AST` rejected); TTL, engine settings and COMMENT are clauses of the lock DDL; `layers` in `modhouse.yaml` and `layer` in `module.yaml`; roles source / sink / pass-through, and a table whose writer the server did not confirm skipped by the stream checks; `layer_order` on by default (nothing without `layers`); ten static model checks plus `public_contract` in `check consistency` (base columns read between the base and the head of the upgrade install, mark `-- +modhouse breaking <object>: <reason>`); `public_tested` counts contracts (scenarios: Later); notes of `validate` name what was not checked; GUESSES #60–#62; golden case `layers`, `TestRefreshConfirmsEdges`, `TestPublicContract`; examples/shop on `standard: recommended` with six checks |
| P2 | Publication cleanup (before the release) ✅ | prepare the source tree for public sharing | initial source-tree check done 2026-11-17 |
| C0 | Groups of the CI (before the release) ✅ | `commit`, `full`; `-race` in one environment; the commit rule changed ([C0](#v01-ci-groups-first-of-the-remaining-stages)) | each group runs by name, the workflows read the same groups, the times measured, a full run green |
| M0 ✅ | Rules review (before the release) | a malformed section marker is a project error, `-- +modhouse up` / `down` the format (`+goose` still read); repeatable migrations removed from the code, a leftover directory is a project error; a DSN over HTTP refused; a cosmetic edit of an applied migration passes and `reapply` refuses it; `install` does not bootstrap over objects that differ from `schema.lock`; `Distributed` not hindered (probes stay in the scratch database, sharding does not fail a valid schema), a compose of 2 × 2 for 26.10 cluster, RMV placement (`one`, `one_per_shard`), synchronous state writes, project errors, one `level` for every rule (`error`, `warning`, `disabled`), exceptions, fixes of the rules, `module_visibility`, `no_foreign_writes`, `destructive_change`, `validate` renamed `lint`, `dump` renamed `schema dump`, `rollback --from`, `new migration` and `migration rebase` removed ([v0.1 rules](#v01-rules--what-a-rule-is-before-the-v010-release)) | each finding of the review is a test; no rule stops `install`; a project error cannot be configured; examples, corpus and adoption rehearsal pass or list new findings; specs updated; no spelling of a marker runs Down in `install`; no code path, flag, setting or state table of repeatables remains; an HTTP DSN stops every command before any statement; a comment added to an applied migration loses no data; ci-local green |
| M0a | `schema refresh` hardening (before the release) ✅ | written files always proven, the last migration in `schema.lock`, `DROP` / `RENAME`, `EMPTY` and query settings kept, refusals of what it cannot model, bounded waits and cleanup, `ALTER` of objects with placeholders ([M0a](#v01-rules--what-a-rule-is-before-the-v010-release)) | each case of the review is a test; after a successful refresh a fresh install equals the migrated database; corpus, examples and adoption rehearsal pass; specs updated; refresh always ends with the proof of `check consistency`, a hand edit fails it, `check` runs that proof before the tests; ci-local green |
| M0b | New rules and checks (before the release) ✅ | `file_encoding`, `empty_migration`, public objects of a module, `duplicate_stream_group`, `mv_on_replace_rmv`, `dict_query_qualified`, `down_roundtrip` ([M0b](#v01-rules--what-a-rule-is-before-the-v010-release)) | golden cases and a test of the server fact per rule; examples, corpus and adoption rehearsal pass or list new findings; specs updated; ci-local green |
| M1 ✅ | Machine contract (before the release) | one JSON document for every outcome and command, stable error codes, four levels, `messages`, `MODHOUSE_FORMAT`, `--report json`, steps with an unknown outcome, a warning of applied migrations without a file ([v0.1 integration](#v01-integration--modhouse-called-by-programs-before-the-v010-release)) | a wrapper tells the causes apart by `code`, also with the connection cut mid-migration; stdout and stderr parse as JSON in every outcome; spec CLI updated; ci-local green |
| T | Tests as files (before the release) ✅ | contracts, scenarios and tests of a migration as folders of SQL, CSV and JSONL compared as the server's text (over `http_url` with `wait_end_of_query`), `test --update`, `check consistency --update`, e2e of the binary on `testscript` ([T](#v01-integration--modhouse-called-by-programs-before-the-v010-release)) | `examples/shop` in the new format, with a tested backfill; a typo in a fixture, a wrong row, an unstable query and a wrong backfill fail clearly; the same results on every release of the matrix; specs updated; ci-local green |
| M2 ✅ | Runs (before the release) | `run_id` in the journal and in the marker of every statement, a guide that reads a failed run from the server; no rollback by run | the queries of the guide find the failed statement of a failed `install` and its outcome per host, on both topologies; ci-local green |
| M3 ✅ | `install --to` (before the release) | an installed module up to a version | `plan` and the run agree; later migrations do not run; bad states refused before any change; ci-local green |
| M3a ✅ | `rollback --to` (before the release) | rollback symmetric with `install --to` and `goose down-to` | the target kept, every module, dependents with `--module`, no-op when nothing is newer; ci-local green |
| M4 ✗ | Guide from db-migrator.go (dropped 2026-11-25) | nobody moves from it; the fact of histories with a rollback flag is in MIGRATING.md | — |
| M5 → v0.2 | CI reports (back to v0.2, 2026-11-25) | for v0.1 a `jq` recipe over the JSON document (TESTING.md); the formats of their own after the release | — |
| M6 ✅ | `examples/starter` (before the release) | the smallest recommended project: two modules, tests, CI files for GitHub and GitLab, its README walkthrough run by the CI | the walkthrough green on every single-server environment and in `project: examples`; the CI files parsed by `go test .`; ci-local green |
| M6a ✅ | History of the shop (before the release) | the templates of the playbook as migrations of `examples/shop`, the playbook showing the files, every migration down and up in `project: examples` | the whole history rolled back and installed again equals a fresh install; the marked blocks equal the files; ci-local green |
| M7 | Databases with engine `Replicated` ✅ | `topology.mode: replicated`, files without `ON CLUSTER`, one journal for all shards, a scratch database of the same engine, unfinished DDL from the log of the database, every object on every replica ([M7](#v01-replicated-databases-before-the-v010-release)) | the whole cycle on 2 × 2 from different shards, a replica down, concurrent runs; two new environments; specs updated; ci-local green |
| H16 | Final hardening (before the release) ✅ | faults, the contract across commands and outcomes, secrets, the rules on real schemas, the matrix ([final passes](#v01-final-passes--hardening-and-refactoring-before-the-v010-release)) | no known defect of M0–M7 open or unlisted; golden test of the JSON format; a rehearsal of a takeover on the release candidate; ci-local green |
| RF | Refactoring (before the release) ✅ | RF0: gates of dead code, cognitive complexity and fuzz tests; review by area, dead code, layers, coverage, docs against the code; no change of behaviour | tests, golden files and JSON contract unchanged; fewer lines; docs match the code; deny-list check passes; ci-local green (the adoption rehearsal: stage 10) |
| CF | Configuration of objects (before the release) ✅ | `modhouse.yaml` names no object (no `policies`, `graph.opaque`, `unread_objects.external`; `layers.other_databases`); `objects` of `module.yaml` (allow with a reason, replicas, opaque; project error `module_objects`); a folder is a tag and, named like a layer, the layer; contradicting hints of a layer are violations ([CF](#v01-configuration-of-objects-before-the-v010-release)) | no key of modhouse.yaml names an object; what policies gave is tested through objects and folders; the examples in layer folders; ci-local green |
| EX | Streams in the example (before the release) ✅ | `stream_errors` refuses `*_skip_broken_messages`; `examples/shop`: raw keeps each message as it came, orders by an MV, payments deduplicated by an RMV; tests of the examples in `examples/`. Follow-up 2026-12-02: the objects of a stream named by its topic (`kafka_order_v1_event`, `mv_raw_…`, `raw_…`; POLICY.md), raw parses nothing, the views into core parse and skip what does not parse (no `parse_error` columns, no parsing or rejecting views); the history of the example rewritten for it, which `project: examples` accepts (`internal/ci`, `exampleBase`); follow-up 2026-12-03: the query of an MV changed by a re-create under a paused stream, the pause of another module's stream allowed by `no_foreign_writes` | the example loses no message, proven by its scenarios on every release |
| LK | Lock on a single server (before the release) ✅ | a lock by DDL with generations for `single`, `KeeperMap` stays for clusters; probes first ([LK](#v01-lock-on-a-single-server-before-the-v010-release)) | two concurrent installs on a single server run one at a time; takeover after `ttl`; `lock.enabled: auto` on for `single`; fault tests; ci-commit green |
| CT | Contracts of consumers (before the release) ✅ | contracts in a subfolder per consumer, named by file, `public_tested` by the reads the server reports; the example brings a consumer's query by a submodule ([CT](#v01-contracts-of-consumers-before-the-v010-release)) | the example's consumer query brought in, checked by its contract and run by the e2e; ci-commit green |
| S | Documentation site (before the release) | a landing page and pages of documentation, in English, built in CI from the Markdown of the repository: the flow, CI, features, audience, modules and layers, an example database, commands, rules, FAQ, the three ways to start, comparison, tested versions, cluster and non-cluster mode ([S](#v01-documentation-site-before-the-v010-release)) | every section present and matching the code of the release candidate; commands, rules and versions are generated from the code; no text kept in two places; deny-list check passes |
| 10 | Release | `v0.1.0` tag, binaries, image; packages by GoReleaser (deb / rpm / apk by nfpms, a Docker image to build `FROM` with the modules copied in); a Homebrew tap and a Helm chart (a Job as a `pre-upgrade` hook, the DSN from a Secret) only with the user's consent: they are repositories of their own (db-migrator.go, [research/DB_MIGRATOR.md](research/DB_MIGRATOR.md)); the init-container image of M6, and `examples/starter` published as a template repository (with consent, copied at each release) or `modhouse init`, decided then, the CI files of the starter run once on a real pull request; **Reproducible adoption rehearsal:** keep the test script with its schema or implement the scenario in `examples/` using synthetic data; the step `CROSS_VERSION=26.10` green or listed with its reason; **a rehearsal of a takeover** with a partly applied history on the release candidate (moved from H16); `govulncheck` on the release candidate, no reachable vulnerability without a recorded reason (from RF0) | release published, the rehearsal passed; the adoption rehearsal that the criteria of H5 / H11 name runs from a commit |

Stages 2–4 can run partly in parallel after stage 1. Hardening: H0 → H1 → H2 → H3 → H4; H5
and H6 after H4; H9 last (its matrix grows with each stage). The remaining steps are
numbered in the order they run (renamed 2026-11-09; commits before it name them by the old
numbers: H12 → H11, H11 → H12, H10a → H13, H10b → H14): H10 (fixes from the ClickHouse
source, added 2026-11-09: defects of what exists come before new behaviour), H11, H11a
(added after H11: the refusal of equal values it left is part of the interface of
refresh; done) and H12
(added 2026-11-08: the behaviour of `schema refresh` and `modhouse check` are part of the
public interface of `v0.1.0`; the corpus and the data checks of H13 run on the new
refresh), H13a / H13b (data safety; before the release since the review of 2026-11-08), H15
(DWH layers and model checks, added 2026-11-15), P2 (the cleanup for publication, added 2026-11-17), C0 (groups of the CI, added 2026-11-23), M0 (the review of the rules, added 2026-11-23), M0a (`schema refresh`, added 2026-11-23), M0b (new rules and checks, added 2026-11-23), M1–M6 (integration with programs and CI, added 2026-11-23, with T, tests as files, right after M1), M7 (`Replicated` databases, added 2026-11-23), H16 and RF (the final hardening and refactoring, added 2026-11-23), S (the documentation site, added 2026-11-24), then stage 10. H14 (corpus depth: shards, ClickHouse's own tests, PostHog / Snuba) after the release.
Functions / named collections (former H7) and 2×2 on every release of the `cluster` mode
(former H8) moved to v0.2: the initial release tests sharded topologies separately. Before the release,
2×2 runs on 26.10 (M0) and for `replicated` (M7), because the defects of shards found
on 2026-11-23 are in the `cluster` mode.

**Cleanup in the remaining steps** (audit of 2026-11-09: `deadcode` with the integration
and corpus tags, a count of uses per declaration, reading). The hardening changed much of
the code, and little of it is dead today: leftovers of removed features (phases, hashes
of `SHOW CREATE`, regexes over `EXPLAIN`, `normalise.go`, `deps.go`) are gone; the
redundancy is duplicated helpers and the mechanisms H11 replaces. Each item goes to the
step that touches the code anyway; an item of a later step is not cleaned earlier (it
would be done twice).

- **H10 (independent of the later steps, ~190 lines) ✅ (2026-11-09):** done as listed
  except two items the code disproved — `script.section` is not constant (rollback runs
  `Down`), and the two topological sorts keep apart (other comparators and errors); the
  quoting helper follows the server (backslash escapes, `formatQuery` of 25.5 / 26.10).
  Outcome of the fixes: A1–A4 fixed with a probe that fails without the fix (A2, A3 by
  construction); A5 reproduced and named a server fact, tested with the profile on the
  connection (no separate server config); A6 reproduced under load by the corpus on 25.5.11 (Highlight) and fixed by making every
  `DROP` synchronous (no rule); `mutations_sync = 2` as a default was dropped (it stalled
  the distributed DDL queues); the stale
  lock is taken over by a strict `UPDATE`, not delete + insert (25.5 showed two holders
  with a strict delete: a row created again repeats its Keeper version); the
  `odd` config found the implicit `auto_minmax_index_*` indexes of 25.5–25.8 (GUESSES
  #56, dropped from what ModHouse reads; tested per table, since on 25.5 the setting on
  the server fails ordinary mutations); the two splitters of statements became one
  (goose gets the statements of the lexer). Items:
  - **bug:** the rule names live in two lists that drifted — `config.BuiltinRules` lacks
    `hidden_password` (documented in spec CONFIG), so turning it off fails with
    "unknown rules"; the list built from `rules.Builtin()` plus the planned rules;
  - `config.Rule.Params` (`yaml:",inline"`) accepts any key under a rule and nothing
    reads it: a typo (`enable: false`) leaves the rule on silently — unknown keys
    refused;
  - the v0.2 keys `module_sets` and `verify.ignore` are parsed and ignored — refused when
    set, like a planned rule turned on;
  - dead: `sqlfile.RefNames`, `ddl.Table.Dependents` (selected, never read), `mvTarget`
    (tests only), `engineDictionary`, `project.Kind*` (`function` is never produced);
  - one set of object kinds instead of four (`ddl.Kind*`, `project.Kind*`, literals of
    `sqlfile.Source`, `config.Kinds`), one identifier / string quoting helper instead of
    six (two escape styles: `` ` `` doubled and backslashed), one decoder of string
    literals instead of three (`settings.go` loses `\n`, `\t`, `\0`), one "lock entry
    unchanged" check (`dump.go` `unchanged` and `schemalock.go` `lockDDL`), the constant
    field `script.section`; two topological sorts (`objects.go` `topo`, `graph.Sort`)
    merged only if a comparator keeps it simple;
  - `PASSWORD '[HIDDEN]'` is found in four places (rule `hidden_password`,
    `ddl.hiddenPasswords`, `SourceBindings`, `Normalise`): A4 generalises the two that
    stay after H11; A3 checks that goose splits a `;` inside a `//` comment as the lexer
    does;
  - tests for `cli.WithRules` / `cli.WithEngineOptions` (the embedding API, untested):
    the API was removed 2026-11-14;
    DESIGN "Facts the design rests on" no longer names `EXPLAIN QUERY TREE`.
- **H11 ✅ (2026-11-09):** done as listed. The history is the scripts the scratch install
  ran, recorded as written (not a second static model of which migrations run: the
  install knows), followed by `sqlfile.History`; `validate --base-ref` makes the same
  pass statically (base schema, new migrations and changed repeatables) for rule
  `alter_of_templated_object`. A file from a migration names its object unqualified
  (rule `file_object_name`, found by the corpus refreshed from its migrations alone, a
  new step of `TestCorpus`). The lock entry gets the placeholders of the definition by
  their values in the server's text (`ddl.Template`, literals normalised as the
  canonical DDL normalises them, a setting `name = ${VAR}`); a value that does not tell
  one place is refused — two variables with one value were no longer supported (they
  were with sentinels; H11a supports them again, by position). The second
  install of the proof runs only when a file is not the schema file the install ran
  (ci-local timed out on the clusters when every refresh installed twice). The proof found
  two server facts the old refresh wrote silently: a column added by `ALTER` under
  `data_type_default_nullable` (the file makes it Nullable; `check consistency` used to
  find it later) and the name of the scratch database stored by `cluster(…,
  currentDatabase(), …)` (now normalised, GUESSES #59). `Engine.RefreshSchema` removed
  (`RefreshSchemas` only); `chtest.EagerDictionaries` stays (a broken dictionary fails
  its `CREATE` on that config), `SkipEagerDictionaries` removed; the `RESTORE DATABASE`
  oracle not taken (needs a backup disk, H14); the `formatQueryOrNull` check of the
  split is what the corpus already does by running each statement alone. `dump` of a
  live database keeps no placeholder but the database variable (the roadmap's
  "provenance when the migrations are given" is `schema refresh`: a live database has
  no history of what ran).
- **H11 (~750 lines of code, ~400 of tests):** the sentinels and bindings of `diff.go`
  (`redumpWithSentinels`, `sentinelDump`, `sourceVars`, `quotedDictionaryVar`,
  `ErrNoScratch`), `internal/ddl/vars.go` whole, the regex transform of `dump.go`
  (`rewriteDB`, `stripDB`, `rewriteLiteral`, `replicatedArgs`, `splitArgs`;
  `DatabaseLiterals` loses its only caller) replaced by the token rules of `Normalise`,
  `bind` / `objectSources` / `Restore` and the CLI's restore findings, the `sentinels`
  option, `ErrEagerDictionaries`, `server.LazyDictionaries`, `PrepareQuoted` /
  `InString`, `chtest.EagerDictionaries` / `SkipEagerDictionaries`; the API of refresh
  decided (`Engine.RefreshSchema` has test callers only); tests merged where they
  converge (`TestRefreshVerbatimAndSentinels` / `TestVarValues`,
  `TestDatabaseNamedLikeSchemaWords` / `TestCanonicalDatabaseNamedLikeColumn`), the
  sentinel tests removed.
- **H12 (~50 lines):** one scratch factory for `schema refresh`, `check consistency` and
  `modhouse check` (the test-environment gate, the admin connection, the cluster from
  `Topology.Mode` — three copies — and `modhousetest.ScratchDatabases`);
  `testenv.Env.Allowed` (every caller checks the gate itself); the base revision passed
  one way (`BaseFS` and a `base fs.FS` parameter); `modhousetest.Run` /
  `RunConsistency` next to `RunProject` without overlap.
- **Kept:** the `finding()` markers (matched through an interface), the public options and
  aliases (`SingleNode`, `Cluster`, `WithAppliedBy`, `cli.WithOutput`,
  `config.Extension`), `chtest` (shared by the integration tests), the goose-shaped
  `state.Conn`.

**Code review of 2026-11-12** (duplication, Go idioms, SOLID, dead code, readability;
four reviewers by area, every finding checked in the code). Done in six commits
(9da4eb7 … f79870e): six bugs fixed (a nil lookup panic in `Rollback`, `ALTER TABLE IF
EXISTS`, expression arguments of Replicated engines, the lock timeout after the
deadline, the message of an unterminated placeholder, `MacroStrings` on a join),
dead code removed, shared token helpers and `constructAt`, `internal/chsql`,
`lockedRun`, `compareDDL`, `refresh.go` split, CLI `engineRun`, `chtest.Env.SQL`,
shared test helpers. Left, in this order (each a commit after a green ci-local):

1. *Done.* **CLI output through cobra:** commands write to `cmd.OutOrStdout()` /
   `ErrOrStderr()` instead of `a.s.stdout`, so `WithOutput` becomes `SetOut` / `SetErr`
   and a wrapper that calls `root.SetOut` captures everything; `output` gets the writer.
   The helpers that read `a.cfg` directly (`modulesFS`, `engineOptions`, `http`,
   `rebase`, `saveDump`, `project`) take the config from `engineRun` / `a.config()`
   instead of relying on an earlier call. Split `checkCommand` like the others
   (`consistencyCommand`), close the admin connection with `errors.Join` in
   `consistency` and `check` as `scratch()` does. ~S–M.
2. *Done* (in `internal/project`, not public: `Project.NewMigration`, `Project.Rebase`).
   **Domain logic out of the CLI:** `new migration` and `migration rebase` (version
   allocation and collision, the timestamp layout, the rebase arithmetic, the header
   template) move to the root package (`NewMigrationFile`, `RebasePlan`); the CLI keeps
   file I/O and printing; unit tests without the binary. ~M; public API, discuss the
   names first.
3. *Done* (`ProjectReport.notRun` marks the steps left). **`modhousetest.Project.Check` straight-line:** validate → database → install → test
   → drop → consistency with a `skipRest(from)` helper instead of the loop over step
   names that writes `rep.Steps[i+1]`. ~S–M.
4. *Done* (`chtest.Env.Files`, `WriteFiles`, `Scalar`, `Strings`, `Env.Database`; `@replicated(NAME)` in test SQL). **Tests:**
   - the shop module once, in `testdata/shop/` with `@on`, for the integration tests and
     e2e (now `shopFS` and the e2e copy), and one `chtest.WriteFiles` instead of three
     file writers;
   - `TestRefreshSchemaMakesConsistencyPass` uses `modhousetest.Consistency` instead of
     its own upgrade-vs-fresh comparison;
   - `TestCLI` phases named: the e2e helpers take the `*testing.T` of the phase (then
     `t.Run` per phase, `if !t.Run(...) { return }`);
   - generic `scalar[T]` / `strings` row helpers instead of `count`, `serverVersion`,
     `parts`, `usersHas`, `fixture.tables` / `objects`; `chtest.NewDatabase` returns
     the database name; one DSN helper for `chtest.Opener` and `NamedDatabase`;
   - drop `cli/root_test.go` `TestExitErrorCode`, reuse the `run` helper. ~M.
5. *Done:* `Inventory` without the `all` run (`declaredNames` includes skipped objects
   anyway), `planRepeatables` takes the recorded checksums, `RefreshSchemas` and `Dump`
   read the facts once (`dumpFacts`). *Dropped:* `ddl.Collect` is a loop over `SHOW
   CREATE`, not a batch, so nothing to gain; one topological sort is not simple (the
   module graph sorts names with a heap and reports a cycle path, `topo` takes a
   comparator and lists what is left); `selectedObjects` would save two loops.
   **Root package, larger:**
   - `Inventory` / `Dump` build the object set without partial `run{e, p}` values
     (`newObjectSet(opts, p, ro, db)`, `planRepeatables` takes the map, not a
     `*snapshot`); the redundant `all` run of `Inventory` goes; check that `db=""` does
     not change `selectRefs` for them;
   - `canonicalDDL` (diff, proof) and `checkLocks` read DDL with the batched
     `ddl.Collect` instead of `ShowCreate` per object;
   - `RefreshSchemas` reads the facts of the database once for all modules (tables,
     current database, graph, version, replica defaults), not per module;
   - `existingObjects` named results and one `selectedObjects` for `run.go` and
     `verify.go`;
   - one topological sort only if `graph.Sort` takes a comparator simply (H10 kept two).
   ~M.
6. *Done* (decided with the user 2026-11-13): `JournalEvent`, `check consistency --parallel`, `cli.Config` / `cli.Engine`. **API names (break, before v0.1.0 only):** `modhouse.Event` → `JournalEvent`;
   `modhousetest.Consistency.Parallel` exposed as `check consistency --parallel` or
   dropped; `cli` gets an accessor for wrapper commands (`cli.Context(cmd)` → config,
   Engine) or the package doc stops promising them. Discuss with the user first.
7. *Done:* `goose.Runner` takes the database from its `State`; `ErrNoCheckGrant` dropped
   (25.5, the oldest supported release, has CHECK GRANT; checked on 25.5.11);
   `rules/builtin.go` split into `modules.go`, `migrations.go`, `objects.go`,
   `statements.go`, `views.go`; `rules.Graph` is `graph.Modules`; `LineDiff` on `align`.
   *Dropped:* `internal/session` (goose depends on `state` for the records anyway); one
   way to count replicas (placement counts the hosts of the cluster, the insert quorum
   the replicas of one table: different questions) and `replicaMacros("")`
   (`clusterAllReplicas` needs a cluster); `sqlfile.CallArgs` (the three splitters
   return different things: token lists, the index of a one-token argument, every
   string at any depth); the `Context` iterators (the split by family was the gain).
   **Small, any time:** `state.DDLSettings` and the session settings (`Marker`,
   `OutputModeSetting`, `CommentSetting`) to `internal/session` so goose depends on it,
   not on `state`; `goose.Runner.Database` from its `State`; one way to count replicas
   (`system.clusters` vs `uniqExact(hostName())`) and `server.replicaMacros("")` instead
   of the `"the server"` branch of `checkMacros`; `rules/builtin.go` (846 lines) split by
   rule family with `statements()` / `objects()` iterators on `Context`; `rules.Graph`
   to `graph`; `checkGrants` logs when CHECK GRANT is unsupported (or drop
   `ErrNoCheckGrant` if 25.5 always has it); `call`-argument splitting (`scanner.args`,
   `engineArg`, `MacroStrings`) as one `sqlfile.CallArgs`; `LineDiff` on the Myers
   `align` of `template.go`.

**Removing goose (decided 2026-11-13, before v0.1.0).** *Done 2026-11-13*:
`internal/runner` replaced `internal/goose`; `sqlfile.Prepare` no longer adds the goose
header and `;`, so the line of a failed statement is the line in the file;
`state.Store.Record` lost its connection argument and `ModuleJournal` (goose's store
used them); the pinning tests (`runner_integration_test.go`) found that a migration
with an empty Up and a Down section failed under goose ("must start with '-- +goose
Up'"), now recorded as executed. ModHouse keeps goose's file
format and runs the statements of its lexer itself; `pressly/goose` leaves `go.mod`.
Why, what is lost and the alternatives: [research/GOOSE_REMOVAL.md](research/GOOSE_REMOVAL.md);
for users: [guides/FROM_GOOSE.md](guides/FROM_GOOSE.md). No public API, state table or
file format changes. One commit after a green ci-local; ~S–M. Steps:

1. **Pin the behaviour first** (tests green on goose, before any change), in
   `internal/goose` integration tests or the root ones where they fit:
   - a migration whose Up section is empty (only comments) is recorded as executed;
   - the `executed` event is written after the last statement, not before;
   - a failing second statement: the first stays applied, a `failed` event with the
     error, the migration pending; the same for Down (`down: ` prefix);
   - `;` inside a literal, a `/* */`, `//` and `#` comment, two statements on a line,
     a `StatementBegin/End` block: what the server receives (`system.query_log` by the
     `log_comment` marker);
   - every statement carries the settings of the run and the `log_comment` marker;
   - `NO TRANSACTION` and `ENVSUB` annotations are ignored.
2. **`internal/runner`** replaces `internal/goose` with the same API (`Runner`, `Script`,
   `Migration`; `Exec`, `Up`, `Down`):
   - statements: `sqlfile.Statements(prepared)` of the section (Up for `Exec` and `Up`,
     Down for `Down`); the text from the first to the last token (as `blocks.go` cuts it
     now);
   - each statement: `ExecContext` with the context of `Runner.context` (settings,
     marker); a debug log line per statement (file, index, line, text) in place of
     goose's;
   - success of `Up` / `Down`: `State.Record` of the event `journalStore.Insert` /
     `Delete` writes now (executed or reapply; rollback), with the duration;
   - failure: the `failed` event as now, its error prefixed with the statement:
     `statement 2 of 3 (line 14): <error>` (Down: `down: statement …`);
   - context cancellation between statements stops before the next one.
3. **Remove** `internal/goose` (`blocks.go`, `journalStore`, `cause`, `debugHandler`),
   `go mod tidy` (goose, `mfridman/interpolate`, `sethvargo/go-retry`,
   `go.uber.org/multierr` and what else only goose needed); `architecture_test.go` and
   the DESIGN "Import rules" table: `internal/runner` in place of `internal/goose`.
4. **Tests of the new runner**: the cases of step 1 green without goose, plus the
   statement index in the `failed` event (unit test with a fake connection where
   possible, the rest integration).
5. **Docs**: DESIGN rows "Migration engine" (the loop, the journal, no goose),
   "Variables" (no "before goose"), the package tree and import table, the H10 note
   (no "goose alone cuts"), "Statement interception"; MODULE_FORMAT "SQL file
   processing" (no goose header needed for execution; the header is still accepted;
   the split paragraph); STATE_TABLES `failed` (the statement index and line, "Partial
   failure"); CLI.md where it says goose; README if it does. Keep goose's name where the
   file format is meant.
6. **Full `CI_JOBS=4 make ci-local`**, both topologies, the fault test
   (`TestPartialOnCluster`) and e2e; then commit.

**Maintainability pass (decided 2026-11-13, before v0.1.0).** Assessment of 2026-11-13:
~17.6k lines of Go outside tests, ~10.3k of tests, ~23k of docs; 4 direct dependencies;
unit coverage high where the logic is pure (rules 97%, envsub 98%, graph 93%, sqlfile
92%) and low where the server is needed (root 18%, state 15%, runner 13%, server 12%;
covered by the integration matrix, not measured). Risks, most expensive first:
`internal/ddl` follows the server's output across releases; the public API of the root
package (136 exported identifiers) becomes a promise at v0.1.0; docs larger than the
code drift; two flaky tests make a red ci-local untrustworthy; the review of 2026-11-12
grew the code (+225 lines) with abstractions that did not pay off. Steps, each a
commit after a green ci-local:

1. *Done:* `make cover` (unit, integration, the fault test and e2e through a binary
   built with `-cover`, both topologies of 26.8): 87.5% of statements (unit alone: root
   18%, state 15%, runner 13%, server 12%; with the rest 86%, 84%, 94%, 85%). Tests
   added for the branches that guard behaviour: `TestRollbackRefusals` (no state, a
   version not applied or applied in a module not selected, nothing to roll back, a
   deleted file on reapply; no event written), `TestStatus` (fresh, edited and deleted
   migration, changed and new repeatable, one state table missing),
   `TestEnsureAddsMissingColumns` (state tables of an older release). Left uncovered:
   `Error()` texts, server failures of reads, the lock's contention races,
   `ApplyRepeatables` (no caller in tests or CLI: step 5). Later: `policies` of the
   config reaching the engine (`TestOptionsCarryPolicies`); `ddl.Normalise` and its
   wrapper `normalise` merged (one function with the `quoted` result).
   **Coverage with the integration tests**, measured once (`-coverpkg=./...` over unit
   and integration of one ClickHouse version, both topologies): the untested branches
   of `state`, `runner`, `server` and the root package listed here; tests added where a
   branch matters (error paths of the journal, the lock, preflight), dead code removed.
   The command goes into the Makefile (`make cover`).
2. *Done (the first):* `TestGraphProbesFailures` failed 2 of 15 runs on 25.5: the
   data-flow probe inserted a row into the table an RMV reads, and a refresh of the RMV
   (or the server's retry of a failed one) after it succeeded. A defect of `schema
   refresh`, not of the test: whether a failing first refresh was reported depended on
   timing. The refreshes and dictionaries probes now run before the data-flow probe; a
   running attempt is waited for (`last_refresh_time` is its start), a failed attempt is
   reported even while the server retries; 60 of 60 runs green. *The second* (Keeper
   "Session expired" on an `ON CLUSTER` statement of a corpus migration under four
   parallel environments): the migration is recorded failed and stays pending, as
   designed; kept so (decided with the user 2026-11-13): a statement may have run on
   some hosts, so ModHouse does not repeat it silently.
   **Flaky tests:** `TestGraphProbesFailures` (25.5 single, passed alone) and Keeper
   "Session expired" in the corpus job on a cluster: find the cause; fix the test or
   retry the Keeper session error where the tool should (not in the test only).
3. *Checked, no change:* `checkEnv` has two callers (`check`, `check consistency`) and
   removes their duplicated set-up; `fsPaths` is one 20-line helper of the move of
   `new migration` / `migration rebase` into `internal/project`, which added 43 lines
   and unit tests without the binary. The +225 lines of the review per commit: +102
   test helpers of `chtest` (a non-test package), +52 new API (`--parallel`,
   `cli.Config`), the rest file splits with their comments; no helper with nothing to
   share was found.
   **Abstractions of the review that did not pay off:** `checkEnv` in `cli/test.go`, the
   `fsPaths` layer of review step 2; inline where one caller is left. Measure: fewer
   lines, no new helpers.
4. *Done, nothing to fix:* every command and flag of the binary is in CLI.md (the six
   flags only in CLI.md are marked v0.2); every config key is in CONFIG.md (`sources`
   / `names` are the v0.2 example); the 17 static rules (18 since `materialize_after_add`, 2026-11-14), `layer_dependencies` and the
   four planned rules match CONFIG.md; the state columns match STATE_TABLES.md; every
   Go identifier named in spec/, guides/, DESIGN and README exists; no sentence of 90+
   characters repeats across them; no reference to the removed goose adapter. Volume:
   spec 1.9k lines, guides 1.3k, ROADMAP 0.8k, research 3.1k, upstream 0.9k,
   **history 14.2k** (15 copies of earlier ROADMAPs, kept before the docs were in git):
   "docs larger than the code" was the history. Removed 2026-11-13 (decided with the
   user): earlier revisions of this roadmap are in `git log -p docs/ROADMAP.md`.
   **Docs against the code:** one pass for drift (every command, option, config key,
   rule and state column in spec/ and guides/ exists in the code and the other way
   round); repetition between spec/, guides/ and DESIGN replaced by links; research/
   kept as the record of decisions (not rewritten), each file starting with its
   decision and date.
5. *Done 2026-11-14, otherwise than planned:* no public API at all. Every package moved
   under `internal/` (`engine`, `cli`, `config`; `modhousetest` split into `modtest`,
   the tests of the modules, and `check`, the steps of `modhouse check` with
   consistency); the go-test wrappers (`Run`, `RunConsistency`, `RunProject`),
   `examples/gotest`, `cli.WithRules` / `WithEngineOptions` / `Config` / `Engine` and
   `config.Extension` removed; own rules become configuration (v0.2, "Own rules").
   The plan was: **Public API before v0.1.0** (with stage 10): list every exported identifier of the
   root package, `config`, `cli` and `modhousetest` with its users (CLI, examples,
   `modhousetest`, the adoption workflow); move what no user needs to `internal/`.
   **Discuss the list with the user before changing it.** Decided 2026-11-13: done
   together with stage 10; the table identifier → user → keep / hide is prepared
   then. From main only the library entry points are unreachable (`WithAppliedBy`,
   `SingleNode` / `Cluster`, `cli.WithRules` / `WithEngineOptions` / `WithOutput` /
   `Config` / `Engine`, `modhousetest.Run` / `RunConsistency` / `RunProject`); about 60
   of the 136 root identifiers are result and error types.

**Before switching a project from its previous migrator**: every environment is checked read-only with `modhouse plan
--adopt` (runs `adopt.previous` and checks its names, gaps and squashes; compares an
environment at the head with `schema.lock`); an environment behind the head is compared
only after its missing migrations ran, by its first `install`, which fails before the
modules are recorded installed. Findings from a takeover go into `v0.1.x` patch
releases.
