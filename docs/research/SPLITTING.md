# Splitting modhouse into parts

Research of 2026-11-15: could modhouse be split into parts that people use on their own,
which split is worth it, and what it costs. Outcome: no split into libraries now; new
entry points into the one binary, and one internal boundary (`catalog`) that they all
need. Decisions are in the [roadmap](../ROADMAP.md) (v0.2, Later).

## The question

The starting proposal split modhouse into three parts:

1. a module that talks to the ClickHouse server and builds the object model of the
   database (tables, dependencies, chains: everything the checks need);
2. dump and apply of a schema with placeholders and settings (could the server's
   `--dump-schema`, [ClickHouse#117784](https://github.com/ClickHouse/ClickHouse/pull/117784),
   do it?);
3. the framework: modules, layers, validation rules, tying the others together.

## What exists

The three parts exist today as packages under `internal/` (modhouse is a binary only,
decided 2026-11-14), with import rules enforced by `architecture_test.go`:

| Part | Today |
|---|---|
| 1. model from the server | `internal/ddl` (`ReadGraph`, the probes, confirmed references, canonical DDL by `formatQuery`), `internal/server`; `internal/sqlfile` finds candidates the server confirms |
| 2. dump and apply | `internal/engine` (dump, refresh from history, apply, state), `ddl.Template`, `ddl.Transform` |
| 3. framework | `internal/project`, `loader`, `rules`, `check`, `modtest`, `config`, `cli` |

Part 1 is nearly separate (`ddl` imports neither `engine`, `rules` nor `state`), with
two leaks: `proveGraph`, `dumpFacts` and the facts of the lock live in `engine` next to
apply and state, and `ddl` imports `project` (`GraphOf` takes lock entries, `project.Kind*`):
the model of the server knows the lock format.

Part 2 is two things:

- **2a, a portable dump and apply:** a snapshot of a live database as ordered SQL with
  placeholders, applied to another database or cluster with its own values: moving
  between clusters, a staging clone of production, disaster recovery, single → cluster.
  It needs no modules, lock or state;
- **2b, refresh from the history of migrations and the install of modules with state
  tables:** meaningful only inside the framework.

## The server's `--dump-schema` (ClickHouse#117784)

As of 2026-11-15: open, not merged (the automated review blocks it, CI fails), a source
server of 26.6 or later. It writes `CREATE` statements of databases, tables, views, MVs
and dictionaries ordered by dependency, with the `SET` lines they need; no named
collections, users or grants.

It does not replace 2a:

- no placeholders, and it cannot have them: broker lists, topic and group prefixes,
  passwords are properties of the sources, not of the server; refresh takes them from
  the history (`ddl.Template`);
- nothing about `ON CLUSTER`, `Replicated*` paths or a change of topology;
- no late start of streams: a Kafka table and its MV created in dependency order start
  consuming on the target before the chain is complete (modhouse creates initiators
  last, DESIGN.md "Order");
- its minimal `SET` lines may change types on replay (the review's main concern).

Where it helps once merged: an oracle of order to compare modhouse's with on 26.6+, a
backend of the dump of a live database (adopt, 2a), its list of needed settings next to
the ones modhouse pins.

## The candidates and how they would be used

### `catalog`: the model of a database from the server

- **Who:** authors of tools around ClickHouse (lineage, data catalogs, linters, IDEs),
  platform teams with internal portals.
- **Use:** "what depends on this table" in an internal portal without parsing
  `create_table_query` with regexes or sqlglot (and falling into a CTE named like a
  table, `dictGet`, Kafka → MV → TO); a DataHub / OpenMetadata connector with static
  lineage of MV chains and dictionaries next to the one from `query_log`.
- **Reality:** those users write Python; a Go API reaches few. The form that reaches
  them is a command with a JSON format: `modhouse catalog --json` (objects, kinds,
  engines, columns, references with who confirmed each, comments, `aggregates`).
  The code exists.
- **Verdict:** needed, as a command and a documented JSON format; the Go API stays
  internal.

### A linter without a project (zone 1)

- **Who:** teams whose ClickHouse migrations live in goose, golang-migrate, Flyway, dbt
  or a plain folder of SQL.
- **Use:** a pre-commit or CI step over a folder of SQL: `ON CLUSTER` in every DDL,
  `IF NOT EXISTS`, no `SET`, no `RENAME` of a table MVs fire on, `ADD INDEX` without
  `MATERIALIZE`, no `[HIDDEN]` passwords.
- **Reality:** the rules useful without modhouse's layout are `on_cluster`,
  `idempotent_ddl`, `no_set`, `hidden_password`, `materialize_after_add`, partly
  `rename_of_view_source`; the others need modules or a lock. Little competition
  (sqlfluff knows the dialect poorly, Atlas lint for ClickHouse is paid). No separate
  binary: `modhouse validate` on a bare folder of SQL without `modhouse.yaml`.
- **Verdict:** needed and cheap; an entry point: a team tries the linter, then takes
  the rest.

### Lineage and documentation from the lock

- **Who:** analysts and BI asking where the data of `v_orders_enriched` comes from; reviewers
  asking what breaks if a raw table changes.
- **Use:** `modhouse docs --out site/`: the graph by layer, the public objects with
  their COMMENT and columns, the impact of a change.
- **Dependencies:** builds on H15 (layers, `public`, `public_documented`) and reads
  the lock without a server connection.
- **Verdict:** needed, a command of modhouse (it extends "Impact analysis and lineage
  export" of Later).

### Own rules as configuration

- **Who:** teams with conventions of their own ("every mart table is partitioned by
  month", "no Nullable in a sorting key").
- **Use:** a rule as a selector (layer, kind) and a query over the catalog of the
  scratch install, in `modhouse.yaml`.
- **Reality:** already v0.2 ("Own rules as configuration"); an evolution of the core,
  not a part. Revisit when adoption shows that teams turn
  layers on.
- **Verdict:** needed, v0.2, as planned.

### `portable`: a schema moved between clusters

- **Who:** SRE / DBA moving clusters, cloning production into staging, recovering,
  going single → cluster.
- **Use:** `modhouse schema export --to dump/` with `dump.replace` rules,
  `modhouse schema import dump/ --vars staging.env --skip-tag external`, then `modhouse
  diff` of source and target.
- **Reality:** episodic (a move a year, not a daily task); today `BACKUP` /
  clickhouse-backup (schema and data, no parameters) or `SHOW CREATE` with `sed`, and
  `--dump-schema` for the order on 26.6+ once merged. modhouse would add placeholders, a
  late start of streams (staging that starts reading the production topic is a real
  incident) and the proof by diff: a real pain, a narrow one. Missing besides the
  commands: dump and apply without a project, secrets (`[HIDDEN]` without
  `displaySecretsInShowAndSelect`: a placeholder by rule or an error), a change of
  topology as an explicit, server-checked transformation (projects keep the decision of
  stage 7: no rewriting of SQL per topology), external objects skipped or created last.
  Out of scope: data, users, roles, grants, named collections.
- **Verdict:** later, on demand; the internal boundary comes almost free with `catalog`.

### The test framework (`modtest`) on its own

- **Who:** teams testing MV logic on ClickHouse without modhouse.
- **Reality:** scenarios depend on installing the schema, cleaning the declared tables
  and modules; without modhouse something else must install it. dbt tests and pytest
  cover the need.
- **Verdict:** not needed.

### An executor of install plans

- **Who:** other plan generators (an Atlas-like diff, a dbt adapter).
- **Reality:** none exists; Atlas and dbt have their own executors.
- **Verdict:** not needed.

### The corpus and the version matrix

- **Who:** ClickHouse maintainers, tool authors.
- **Reality:** modhouse's own test bench; an idea to offer upstream (with
  `--dump-schema`), not a product.
- **Verdict:** not needed as a part.

### Other splits considered

- **By check zone** (DESIGN.md): zone 1 static, zone 2 scratch databases, zone 3 the
  live server. The useful piece is zone 1 without a driver: the linter above, as a
  mode, not a binary.
- **By language of the user:** a Python wrapper of the model; the JSON of
  `modhouse catalog` serves every language without one.

## Summary

| Candidate | Needed | Form |
|---|---|---|
| `catalog` | yes | `modhouse catalog --json`, an internal boundary; no public Go API |
| linter without a project | yes | a mode of `validate` on a bare folder of SQL |
| lineage / docs | yes | a command over the lock |
| own rules | yes | v0.2, as planned |
| `portable` | later, on demand | the boundary now, the commands when asked |
| tests alone, plan executor, corpus | no | — |

No split into libraries now: the demand is for new entry points into the same binary.
The one boundary they share is `catalog`, apart from `engine` and from the lock format.

## The boundary

Steps (v0.2, before the commands that use it), each pinned by `architecture_test.go`:

1. `internal/catalog`: `ddl.ReadGraph`, the probes, the confirmations,
   `MarkAggregates`, the columns: a connection in, a snapshot out (objects, kinds,
   engines, columns, references with the source that confirmed each, comments,
   aggregates); imports neither `project`, `loader`, `rules`, `engine` nor `state`;
2. `internal/ddl` keeps the text of DDL (canonical form, `Template`, `Transform`) and
   stops importing `project` (done 2026-11-16: the kinds are `internal/kind`); turning a snapshot into lock entries moves to the
   framework;
3. `internal/portable` when its commands come: the snapshot exported as ordered files
   and a manifest with placeholders by rule, applied with vars, proven by diff; imports
   `catalog` and `ddl`, not `project`, `state` or `engine`;
4. `internal/engine` (2b) uses `catalog` (and `portable`); dump of a live database and
   adopt become thin.

Public Go packages only when an outside user asks for one; the JSON format of
`catalog` is the public interface first.
