# Layers and model checks of a DWH

Research and decisions of 2026-11-15: how DWHs split their models by name, what modhouse
checks of it in v0.1 (stage H15 of the [roadmap](../ROADMAP.md)), and what is left for
later.

## Why

Rule `naming` checks names against the kind of an object (`v_`, `mv_`, `dict_`), its
role (`raw_`, a stream) and its engine. A name alone is cosmetics. What keeps a DWH from
sprawling is the promise a name makes — this object is in this layer, has this role, has
this shape — checked in CI: a mart that reads raw, a fact that reads a mart, an
aggregate written into a plain MergeTree. modhouse already has what such checks need: the
object graph of `schema.lock` (references, `fires_on`, `TO`), kinds, engines and roles.

## Practices

**By layer (stage of processing)** — the most common split; data flows one way, a layer
reads only itself and earlier layers:

| Approach | Layers |
|---|---|
| classic | `raw_` / `stg_` (staging) → `ods_` → `dds_` / `core_` → `dm_` / `mart_` |
| medallion | `bronze_` → `silver_` → `gold_` |
| dbt (de facto standard) | `stg_<source>__<entity>` → `int_` → `fct_` / `dim_` → `mart_` |

**By role in the model** — the role promises a shape:

- Kimball: `fct_` (facts: events with measures, partitioned by event date), `dim_`
  (dimensions: deduplicated by key), `bridge_`, `agg_` (aggregates).
- Data Vault: `hub_` (business keys), `lnk_` (links), `sat_` (attributes with history:
  `load_ts`, hash diff), `pit_`, `brg_`.

**By source or domain:** `stg_kafka__orders` (dbt: the source after two underscores),
`finance__`, `marketing__` — modhouse's module prefix (`reports__`).

**By grain and time, usually a suffix:** `_daily`, `_hourly`, `_snapshot`, `_history` /
`_scd2`, `_latest`, `_v2` (`exchange_rates_history_v3`, `kafka_orders_v1`).

**ClickHouse specifics:**

- `events_local` (MergeTree on a shard) and `events` / `events_all` (Distributed over
  it) — the most common suffix convention of sharded ClickHouse;
- `agg_` for AggregatingMergeTree with `-State` columns, views with `-Merge` over them;
- `_buffer` for Buffer, `_queue` / `kafka_` for streams;
- `_latest`: a view over a ReplacingMergeTree with `FINAL` or `argMax`.

**Avoided:** `tmp_`, `bak_`, `_old`, `_copy`, `test_` in a production schema — leftovers
of manual changes.

## Decisions for v0.1 (H15)

**Implemented on 2026-11-15** as decided below, with these choices made in the
implementation (CONFIG.md "Rules" and MODULE_FORMAT.md "schema.lock" are the
reference):

- the lock (version 5) lists what the server did not confirm in **`unconfirmed`** (a
  `?` after the kind was considered: YAML flow mappings refuse it); a scanned reference
  the `DESCRIBE` of a view does not read is **logged as a warning by refresh** and stays
  unconfirmed, not a problem of refresh (an error would stop projects whose scan is
  right but whose server records nothing, e.g. a parameterised view);
- `aggregates` is computed by refresh from the query **as the server prints it**
  (`as_select`): a `GROUP BY` or a call of an aggregate function of the server
  (`system.functions`, combinators from `system.aggregate_function_combinators`) outside
  parentheses, not followed by `OVER`; `EXPLAIN AST` was rejected: its text is not an
  interface (GUESSES #20, #61);
- TTL, engine settings and COMMENT are read from the canonical DDL of the lock, the
  server's statement: clauses, not references (GUESSES #62); no further lock facts;
- a standard does not turn checks on: each is turned on in `rules:`;
- `public_tested` counts contracts (`tests/contracts`, `table:`); the scenarios would
  need the tables their checks read from the server (`query_log` of `modhouse test`):
  Later. Revised by CT (2026-11-28): the queries of consumers are contracts, and what
  every contract reads comes from `query_log` in the tests of `modhouse check`, where
  the rule now runs (TESTS_FORMAT.md, "Contracts of consumers");
- `public_contract` reads the columns of the base after its install and before the
  migrations of the head (one more query in the existing pair of scratch installs);
  the mark names the objects: `-- +modhouse breaking <object>[, …]: <reason>`;
- a dictionary is a source when the lock has no `source` reference of it (its source is
  outside the database);
- roles and layers live in `internal/rules/model.go`, the checks in `checks.go`; the
  golden case `internal/rules/testdata/layers` reproduces the pitfalls found on a real schema.

Decided with the user on 2026-11-15: layers **by prefix only** (folders and tags later);
model checks **built in and switched on** by configuration — modhouse is used as a binary,
configured by `modhouse.yaml` and env (`${VAR}` in the config); the
`_local` / Distributed pair later.

### The server is the oracle

The checks follow [the principle](../DESIGN.md#the-server-is-the-oracle): **every fact
about an object comes from the server, never from modhouse reading SQL.** The rules are
static — they run in `validate` without a database — because they read `schema.lock`,
and what they use of it was told or confirmed by the server during `schema refresh`
(scratch install): kind and engine, the edges, the canonical DDL from `formatQuery`.

- A check reads only the lock and the configuration (prefixes, layers, parameters); a
  module without a lock is not checked (as `one_view_per_stream`).
- A fact a check needs and the lock does not hold yet is **recorded by refresh from the
  server**, not inferred from the text. Each such fact gets a row in
  [GUESSES.md](GUESSES.md) with how it is asked and the test on the matrix that pins it.
- The prefix of a name is configuration, not a guess: it says which layer the project
  *declares*; the server's edges say what the object *does*; the rule compares the two.
- CTE shadowing and nested aggregation illustrate why the rules use
  dependency information from the server.

#### Edges confirmed by the server (decided 2026-11-15)

Today the reference edges of the lock (`after: {x: ref}`) come from a scan of the
canonical DDL, and the probes of refresh check one direction only: everything the server
records must be found by the scan (server ⊆ scan). An edge the scan finds and the server
does not read stays in the lock — harmless for the order (an object a little later),
a false violation for a layer rule. H15 closes the other direction:

- **refresh checks scan ⊆ server** where the server can tell: for every view and MV, each
  scanned edge is in the tables the server logged for it (`DESCRIBE (SELECT …)` →
  `query_log.tables`, transitive), each `dict` / `source` edge in `loading_dependencies_*`
  or the dictionary probe, each `fires_on` / `to` in `dependencies_*` / `target_table`;
  a scanned edge the server denies is a problem of refresh with its line;
- **every edge of the lock records whether the server confirmed it** (`schema.lock`
  format: e.g. `after: {orders: ref, d: dict?}` or a `confirmed` list — decided in the
  implementation, versioned with the lock);
- **the layer rules use confirmed edges only**; the edges the server records nowhere
  (`dictGet` inside a view, `joinGet`, UDFs, the destination of `Buffer`, parameterised
  views — DESIGN, "Facts the design rests on") are skipped with a warning naming them,
  and the gap is a GUESSES row with its test.

### Composing the prefixes of a name

A name has up to four parts: the module prefix (`reports__`), the prefix of the kind
(`v_`, `mv_`, `dict_`; rule `naming`), the prefix of the layer (`stg_`, `fct_`, `raw_`;
rule `layer_order`) and the entity. Without a rule of composition the two checks read
the same place of the name: a staging view `stg_orders` is refused by `naming`
(`v_*`), `v_stg_orders` is not seen as staging, and the two `recommended` standards
contradict each other.

**Decided (2026-11-15): kind first, then layer** —
`[<module>__][<kind prefix>][<layer prefix>]<entity>`:

| Object | Name |
|---|---|
| staging view | `v_stg_orders` |
| fact table | `fct_orders` (tables have no kind prefix) |
| MV into it | `mv_fct_orders` (its layer is its target's; the name only repeats it) |
| dimension as a dictionary | `dict_dim_customers` |
| raw table, its MV | `raw_orders`, `mv_raw_orders` (examples/shop already does this) |
| view of a mart module | `v_orders_enriched` (no layer prefix: the layer of its folder, `schema/mart/`; the module's layer until 2026-11-27) |

`naming` keeps checking the start of the name after the module prefix; the layer is read
after the module prefix and after the literal prefix of the kind's pattern (`v_*` →
`v_`; a pattern that is not a plain prefix strips nothing). Alternatives considered:
layer first (`stg_v_orders`: unusual, breaks the common `mv_raw_*`), the layer prefix
replacing the kind prefix as dbt does (`stg_orders` a view: shorter, but the kind is no
longer visible and `naming` must be told to skip layered names).

### Layers

```yaml
layers:                       # optional; rule layer_order (nothing without it)
  standard: recommended       # built-in set; the keys below override it
  order: [source, raw, core, mart, export]
  prefixes:                   # the layer of a name (see "Composing")
    raw: [raw_]
  reads:                      # optional, per layer: the layers it may read
    mart: [core, mart]        # (default: its own and every earlier one in order)
  require: false              # true: every object must get a layer
  public: [mart, export]      # read from outside: contract, comment and test rules
  other_databases:            # objects of other databases, by pattern
    "shared.*": source
```

A name without a layer prefix takes the layer of its folder: `schema/core/…` is core
(decided 2026-11-27, ROADMAP CF; until then `layer:` of `module.yaml` gave a module's
layer to such names).

**Roles from the server** (decided for H15), added to the `stream` and `raw` of
`naming`:

- **`source`** — data enters here: a table of a streaming engine (Kafka, NATS, …) or of
  an integration engine (MySQL, PostgreSQL, S3, URL, File, Iceberg, …: engine from the
  lock), a dictionary with a source outside the database (`system.dictionaries.source`),
  a table function read by an MV / RMV (`query_log.used_table_functions` of the probe),
  an object of another database (database-qualified names in `query_log.tables`; its
  layer from `other_databases`, else `source`). `stream` is the streaming part of `source`;
- **`sink`** — data leaves here: the `TO` target of a view with a streaming or
  integration engine (Kafka producer, export to S3 / URL);
- **pass-through** — a `Null` table (a fan-out point: stores nothing, fires its views)
  and a `Buffer` (forwards to its destination) carry the layer of their writer /
  destination and are neither raw nor read ends.

The layer of an object:

1. by its role: a `source` takes the layer of its hint (below) or, by default, the first
   layer; a `sink` and a pass-through take their hint, else their writer's (a sink of
   the export layer is export);
2. a materialized view or RMV: the layer of its `TO` target (the view is the arrow into
   it); an MV without `TO` its own;
3. any other object: its hint — the layer prefix (see "Composing"), else the folder of
   its file named like a layer;
4. none: not checked, or refused with `require: true`.

A hint that says another layer than the object gets is a violation of `layer_order`
(since 2026-11-27): `schema/mart/raw_x.sql`, `mv_mart_orders` writing into `raw_orders`.

Rule **`layer_order`** (static, `validate`, confirmed edges of `schema.lock`): an object
reads (`ref`, `dict`, `join_get`, `source`, `fires_on`, and `depends_on` of an RMV —
waiting on a later layer is the same smell) only the layers `reads` allows it — by
default its own and every earlier one in `order`. An edge to the object's own target is
ignored (incremental MVs and RMVs read what they wrote); an object is exempted in
`objects` of its module.yaml (`allow: {layer_order: <reason>}`). The message names both objects, their layers and the allowed ones.
Distinct from `module_dependencies` (module boundaries, `depends_on`). `reads` replaces
the `strict` flag considered first: a project may need "mart reads core" without "mart
reads raw" in one layer and an exemption in another, which a single flag cannot say.

Built-in layer standard: `recommended` — `order: [source, raw, staging, core, mart]`,
`prefixes: {raw: [raw_], staging: [stg_], core: [fct_, dim_], mart: [mart_]}`,
`public: [mart]`. A project sets its own `order` and `prefixes` over it or instead, e.g.
`source` by role, raw by prefix, core / mart / export by the layer of the module,
`public: [mart, export]`, the core tables the application reads listed for
`unread_objects`. `prefixes`, `order`, `reads` and `public` override a standard as in
`naming`.

Writes outside the schema (an `INSERT … SELECT` of a migration across layers) are not in the lock and not checked in H15 (Later: the server's
`query_log` of the scratch run).

### Model checks

Built-in rules, **off by default**, each turned on in `rules:` (or by a standard that
lists them); parameters under the rule; everything env-expandable
(`enabled: ${MODHOUSE_MODEL_CHECKS}`). Static from `schema.lock` and the config, except
`public_contract`, which compares two scratch installs in `check` (zone 2). The column
"from the server" says where each fact comes from:

| Rule | Checks | From the server | Parameters |
|---|---|---|---|
| `aggregate_target` | an MV whose **outer** query aggregates writes into an aggregating engine (`*AggregatingMergeTree`, `*SummingMergeTree`, …): a plain MergeTree keeps one partial row per insert block. RMVs are exempt (a refresh reads the whole source) | the engine of the target and the `to` edge; **new fact** `aggregates` of an MV, recorded by refresh: the server's AST of the query (`EXPLAIN AST`: a `GROUP BY` of the outer `SELECT`) and its aggregate functions (`system.functions.is_aggregate`, combinators included) for an aggregate without `GROUP BY` | `engines` (added to the defaults) |
| `stream_consumed` | a source stream (not a sink) is read by a view: one without is a dead consumer group or an unfinished change (`one_view_per_stream` checks at most one) | engine, `fires_on` / `to` edges | — |
| `single_writer` | a table is the `TO` target of at most one view (unions written by several views made explicit by `allow` in `objects` of the module); with `scope: raw` (merged from `raw_single_writer`, M0) only a raw table, written only by its view over a stream: other writers mix landing data with derived rows | `to` edges, the role raw | `scope` (`all` or `raw`) |
| `naming` `forbidden` (was `forbidden_names`, M0) | no name matches a leftover pattern (the final schema only: a migration may use `_new` / `_old` on the way) | — (names only) | `forbidden` (default `tmp_*`, `bak_*`, `*_old`, `*_copy`, `*_bak`, `*_tmp`; `test_*` dropped: a business table `test_results`) |
| `unread_objects` | a table or dictionary of a layer before the last, not public, is read by something in the project: a dead end is a forgotten object or a missing reader | confirmed edges of every lock of the project | — (an object read from outside, e.g. by the application, is allowed in `objects` of its module; `external` until 2026-11-27) |
| `public_contract` | with `--base-ref` (`check`): an object of a `public` layer keeps its columns — none dropped or renamed, no type narrowed or changed incompatibly, a public object not dropped — unless the migration that does it is marked (`-- +modhouse breaking: <reason>`) | `system.columns` of the base and the head scratch installs (both already made by `check consistency`) | `allow` (changes treated as compatible, e.g. widening) |
| `stream_errors` | a source stream has error handling (`kafka_handle_error_mode = 'stream'` with a view that keeps the errors, or the engine's equivalent): one bad message otherwise stops the consumer; a number of broken messages to skip is no handling, it drops them (2026-11-27) | `engine_full` (settings of the engine) | `engines` (which engines and settings; Kafka by default) |
| `public_documented` | an object of a `public` layer and its columns have a `COMMENT` | `system.tables.comment`, `system.columns.comment` (recorded into the lock by refresh) | `columns` (bool, default true) |
| `public_tested` | an object of a `public` layer has a contract or a scenario (TESTS_FORMAT.md); since CT a contract by name or one that reads it, in `modhouse check` | `system.query_log.tables` of the contracts (CT) | — |

Not in v0.1: shape promises of role prefixes (`dim_` → ReplacingMergeTree or a
dictionary, `fct_` → partitioned by a date, `agg_` → `AggregateFunction` columns) — they
need the role prefixes of a standard first (see Later).

### Acceptance

- `layers` (with `reads`, `require`, `public`, `external`), the roles `source` / `sink` /
  pass-through and the rules in CONFIG.md, MODULE_FORMAT.md (`layer`, folders since CF), DESIGN.md (rules
  table), POLICY.md (layers, composing prefixes, how to choose checks);
- no rule reads SQL text: refresh checks scan ⊆ server, the lock marks confirmed edges,
  the layer rules use only them; the new lock facts (`aggregates`, comments, the source
  of a dictionary, table functions) written by refresh from the server, each in the lock
  spec and in GUESSES with its test on every release of the matrix; a lock without them
  read as unknown (the rule skips and says to run `schema refresh`);
- golden tests per rule (violation and pass, the pitfalls found on a real schema: subquery
  `GROUP BY`, self-reading writers, sinks, `Null` fan-out, CTE names); integration tests
  for the new facts and for `public_contract`;
- examples/shop on `layers` (`recommended`) with the checks it passes;
- ci-local green.

## Later

- **Layers as databases** (`raw`, `stg`, `mart` databases — common in ClickHouse
  DWHs): needs more than one database per project.
- **More standards:** `dbt` (`stg_` / `int_` / `fct_` / `dim_` / `mart_`), `kimball`
  (`fct_`, `dim_`, `bridge_`, `agg_`), `datavault` (`hub_`, `lnk_`, `sat_`, `pit_`),
  `medallion` (`bronze_`, `silver_`, `gold_`).
- **Shape promises of role prefixes:** `dim_` → ReplacingMergeTree with a version or a
  dictionary; `fct_` → `PARTITION BY` a date, `ORDER BY` starting with a time or a key;
  `agg_` → `AggregateFunction` / `SimpleAggregateFunction` columns and a `-Merge` view;
  `sat_` → a load timestamp and a hash diff; `_history` / `_scd2` → validity columns.
- **Scenarios in `public_tested`:** a public object read by a check of a scenario, by
  the tables the server logs for the checks of `modhouse test`.
- **Superseded versions:** `X_vN` while `X_vN+1` exists and nothing reads `X_vN` (a raw
  table and its Kafka group left behind by a new topic version).
- **Writes across layers outside the schema:** the `INSERT … SELECT` of migrations, from the server's `query_log` of the scratch run.
- **Actual reads (zone 3, `verify`):** who reads each layer on a live server, from
  `system.query_log` — the application reading raw, objects nobody read for N days — to
  replace the exceptions of `unread_objects` with facts instead of a hand-written list.
- **Access by layer:** check or generate grants (a BI user reads only public layers) from
  `system.grants`.
- **The `_local` / Distributed pair** (sharded clusters): dropped on 2026-11-23. Different
  columns of the two tables can be valid (`ALIAS`, a subset, `LowCardinality`), so a rule
  cannot tell them from a mistake ([roadmap](../ROADMAP.md), M0).
- **Own model checks** as configuration (v0.2 "Own rules"): a query over the catalog of
  the scratch install or a pattern of the SQL, for the checks a project wants and
  modhouse does not ship.
- **Lineage by layers:** a command that draws the graph of `schema.lock` grouped by
  layer (Mermaid / HTML) and answers "what depends on this raw table" (extends "Impact
  analysis and lineage export" of Later).
- Data freshness and SLAs: out of modhouse (monitoring).
