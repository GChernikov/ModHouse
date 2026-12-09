# Migrator-independent schema extraction

Status: exploratory; no production behavior changes. Supported standalone baseline passed; explicit bindings and history probes pending.

## Question

Can a schema installed by an arbitrary external migrator be turned into a reproducible, portable schema without reading that migrator's filesystem, version history, or source language?

## Protocol

1. Install the pinned external corpus using its own fixture preparation. Give the dump engine only the live database and a minimal module configuration. Restore the generated files and lock into an empty database without migrations; compare source and target. A known fixture password is supplied out of band, not recovered from metadata. Record failures per schema and topology.
2. For each failure, determine whether another catalog field, executed DDL, an explicitly supplied value, or a scope restriction is required. Only then add a query-log-assisted experiment. Capture only isolated scratch executions; never publish raw queries or secrets. Validate logging completeness, ordering and truncation rather than assuming query_log is authoritative.
3. Exercise current portable dump classification with two independent Kafka objects sharing a broker but differing in topics and consumers. Do not infer shared parameter identity from equal values. Evaluate explicit object/address bindings, shared variable rules, partial expressions, secret handling and unknown fields.
4. Re-dump unchanged and changed schemas; check file and lock stability, parameter name collisions, new/deleted/renamed objects and user-defined bindings. Distinguish equality at known values from portability across environments.
5. Install through a minimal external program (not a ModHouse migration reader) and compare the resulting artifact. Evaluate excluding external migration bookkeeping tables.
6. Compare guarantees with native refresh. Keep the native path unless evidence supports replacement.

## Initial code observations (not experiment results)

- Engine.Dump already reads a live database without provenance, but requires project loading and a module. It sets lock Migration using LastMigration.
- PortableDump names variables by object and address/role; equal values do not imply identity. Existing portable integration tests demonstrate broker and password classification, URL handling, required secrets and a round trip.
- Existing corpus tests dump from an independently installed database, but retain migration files during subsequent validation. The new experiment removes those files from both dump and restore inputs.
- Current native refresh preserves authored placeholders from source history. Executed SQL cannot identify whether a literal was authored, interpolated or computed.
- Metadata-only means no source migration history supplied by the caller; audit catalog/graph internals before claiming no query_log reads anywhere.
- Schema equivalence is not equivalent to data migration, external side effects, production deployment safety, or preservation of masked secrets.

## Results

Baseline: GitHub Actions run 48339847833, ClickHouse 25.3.14.14, single topology. Five eligible corpus cases (Highlight, Umami, Plausible, Uptrace, Trench) and the Kafka parameter probe all reached the dump but failed at ReadGraph: unknown system.tables column parameterized_view_parameters (code 47). Five corpus cases skipped for version/topology. No round trip or parameter assertions ran; this is a catalog compatibility blocker, not evidence against the architecture. The current minimum supported release is 25.5 (docs/spec/VERSIONS.md and internal/ci/matrix.go). The first run incorrectly selected an unsupported 25.3 image. No catalog compatibility fix is justified by that result. Repeat on 25.5 only before expanding the matrix.

### Corrected standalone baseline

GitHub Actions run 48370379444, ClickHouse 25.5.11.15, single topology.

| Schema | Dumped objects | Round trip |
|---|---:|---|
| Highlight | 83 | PASS |
| Umami | 14 | PASS |
| Plausible | 16 | PASS (dictionary password supplied separately) |
| Uptrace | 10 | PASS |
| Trench | 6 | PASS |

All 129 objects passed the existing engine.Diff check after a dump and install with no migration files in either input project. Langfuse and Laminar skipped due to minimum schema version; the clustered Langfuse/Uptrace and replicated GitLab skipped due to topology. This proves neither all ClickHouse features nor creation-time semantics; no claim of strict query_log independence is made until catalog/graph helpers are audited.

TestResearchIndependentParameters also passed: identical broker values produce independent variables by object, both topic strings remain literals, repeat dump of the unchanged database produces identical file bytes and lock. Existing portable classification is insufficient for the required topic/group/consumer expressions.

### Next targeted probes

- TestResearchIndependentExplicitBindings: apply the existing ddl.Bind to both schema files and lock, with explicit address-to-expression maps. Check the source under known variables, reject an incorrect topic prefix, restore into a second database with different prefixes/group/consumer settings and reject an incorrect numeric setting. No new public API.
- TestResearchIndependentHistory: independently measure two known catalog losses (CREATE-only setting, RMV EMPTY), and whether a filtered successful CREATE in query_log retains each. Do not infer original placeholder names or expressions from these queries.

Report each stage with exact ClickHouse version, topology, test name, pass/fail/skip, counterexample and required information. Start with one standalone server and expand only where the evidence justifies it.

Tests: `internal/engine/independent_schema_research_test.go`, tags `integration,corpus,research`. Do not open a PR or launch the full CI matrix during exploratory work.

## Additional synthetic parameterization acceptance cases

These are generic requirements, not a record of any private schema. Use invented object names and values in all fixtures.

- Full string substitution, numeric unquoted substitution, literal suffixes, and two or more variables in one string.
- Independent per-object topic and consumer-group values; explicit shared broker/protocol bindings; distinct consumer and producer topic prefixes.
- Explicit expressions selected by stable object/address, not equality of current values. Check expansion against the source value; mismatch must be reported, not silently rewritten. For masked values, require operator input and distinguish unverifiable equality.
- Dictionary source database/user/password and quoted SQL containing a database reference; test escaping, identifier quoting, and secret non-disclosure.
- Keep server macros separate from application parameters; derived values supplied by the caller, not a new expression language.
- No obligation to recover data migration parameters, connection settings, migration bookkeeping, or deployment flags from a schema snapshot.
- Detect ambiguous matching rules and preserve bindings over repeated dumps. Use synthetic fixtures to test prefix expressions and equal values independently.
