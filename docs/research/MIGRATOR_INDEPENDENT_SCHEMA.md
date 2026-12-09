# Migrator-independent schema extraction

Status: exploratory; no production behavior changes. Supported standalone baseline, explicit bindings, and two history counterexamples passed; repeat-dump probe passed; external process probe passed; lifecycle and log coverage probes passed; cluster placement counterexample confirmed; Replicated database probe pending.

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

### Targeted probes (passed)

- TestResearchIndependentExplicitBindings: apply the existing ddl.Bind to both schema files and lock, with explicit address-to-expression maps. Check the source under known variables, reject an incorrect topic prefix, restore into a second database with different prefixes/group/consumer settings and reject an incorrect numeric setting. No new public API.
- TestResearchIndependentHistory: independently measure two known catalog losses (CREATE-only setting, RMV EMPTY), and whether a filtered successful CREATE in query_log retains each. Do not infer original placeholder names or expressions from these queries.

GitHub Actions run 48370993097: PASS on ClickHouse 25.5, single topology. The explicit bindings test passed both source lock validation and target installation/lock validation under different environment values. Wrong input prefix and wrong output consumer count were rejected. This demonstrates the existing ddl.Bind and lock machinery can represent independent variables, shared variables, composed expressions and numeric settings; it does not demonstrate a production binding configuration API or arbitrary escaping.

Both history probes passed. In the LowCardinality case, the catalog-only CREATE failed without allow_suspicious_low_cardinality_types, while replaying the captured CREATE restored the object and passed Diff. In the refreshable MV case, the catalog omitted EMPTY but the successful initial CREATE retained it in query_log. This is evidence that a schema snapshot alone is not universally sufficient. These are two isolated sequential CREATE operations; no proof of complete history capture, ordering under concurrency, cluster DDL, or retention of secrets. Preserve history-dependent semantics explicitly or fail with a useful diagnostic where evidence is missing. Executed SQL still cannot recover authored variable names.

### Repeat dump and binding stability (passed)

TestResearchIndependentRepeatedDump:
- Start with queue_a, author two bindings in its generated SQL and lock, then add a distinct object queue-a whose name normalizes to the same variable prefix. Compare automatic variable names before/after (the current allocator is traversal-order dependent).
- Recover existing expressions directly from the previous schema by semantic address, apply to the new catalog dump and lock, and check source equality. Compare the unchanged object's file bytes.
- Restore with a changed prefix. Verify that only the explicitly bound object follows it and the newly discovered object's identical source literal stays unchanged.

Hypothesis: the previous schema may itself be the authoritative registry for existing authored parameter expressions, avoiding mandatory duplication in YAML. Need a separate policy for new objects (automatic classification and stable allocation), explicitly supplied bindings before first dump, missing/renamed objects and removed addresses. Name equality does not establish object identity across DROP/CREATE. A repeat-dump test is not proof of migration provenance; never silently migrate bindings across object names or reuse an address with incompatible meaning. No production behavior changed.

GitHub Actions run 48372727645: PASS. The previous schema's expressions were recovered by address, reapplied to both file and lock, and survived restoration with a changed environment prefix. The newly created object's identical source topic remained literal; the unchanged object's authored file bytes were stable. The current automatic name allocator demonstrably changed the existing object queue_a's broker variable from QUEUE_A_KAFKA_BROKER_LIST to QUEUE_A_KAFKA_BROKER_LIST_2 on insertion of queue-a. Reserve existing names before allocating any new ones. This does not yet implement a general reconciliation engine, name reservation, rename/drop handling or conflict detection.

### External process and schema scope (passed)

TestResearchIndependentExternalProgram starts a separate Python process using only HTTP and test connection configuration. The fixture constructs a topic at runtime, executes sequential CREATE/ALTER statements, writes application data and its own migration journal. ModHouse receives only the database and an empty module, not the program, source templates or migration history. The experiment checks:
- successful initial DDL can be isolated with a per-run log_comment (a fixed fixture marker scoped to a unique scratch database) and ordered for a serial program;
- the arbitrary external journal is included by default, but explicit positive selection (Objects("app_*")) excludes it from generated schema and lock;
- the selected application objects restore into an empty database with a passing lock and the full Diff shows only the expected source-only journal;
- the restored schema does not reproduce data migrations.

The fixture is deliberately not a PHP/Goose adapter. A production contract must define credentials/database isolation, capture coverage (including DDL that uses another database), stable explicit include/exclude scope shared by dump/diff/check, dependency closure and an external exit-status gate. Positive selection is a demonstration, not a general negative-exclusion feature. No changes to production code.

GitHub Actions run 48378546686: PASS (25.5, single). The external Python process produced five marked successful DDL statements, a migration journal and three application objects. Explicit selection excluded the journal from schema and lock; restore and lock validation succeeded, and Diff reported only the expected journal on the source. Source contained one seed row; restored application table contained zero. No claim of generic exclusion support or full external migrator integration: the fixture used a controlled serial process, a scratch database and an explicitly selected scope.

### Object lifecycle and incomplete history (passed)

TestResearchIndependentLifecycle is an ambiguity test, not a proposed production policy:
- The same concrete CREATE after DROP/CREATE can yield identical canonical DDL and pass an old parameterized lock. This cannot establish whether the old author intended a variable or a literal in the new definition. If complete serial DDL history is available, existing sqlfile.History should detect a new defining CREATE and identify a subsequent rename; it cannot recover original expressions from expanded SQL.
- Observe that after rename a previous name-based binding no longer has a target. A conservative independent refresh must not silently move or discard authored bindings. Explicitly distinguish removal, rename/replacement and compatible retained address; the correct policy depends on whether the user declares bindings by logical name or by object lifecycle.
- TestResearchIndependentLogCoverage disables query logging on one test connection for one successful CREATE, restores logging, executes another CREATE and flushes the logs. Compare catalog coverage with the observed CREATE trace. No global profile is modified. A flush cannot restore missing entries.

If these probes pass, a policy based solely on current catalog equality cannot promise preservation of external migration author intent; define explicit schema-owned bindings as a separate contract. History should be optional for ordinary catalog reconstruction but required, with explicit coverage assumptions, for guarantees that depend on lifecycle or CREATE-only semantics. Consider explicit declaration of otherwise missing creation facts; a successful restore is necessary but not sufficient for preserving all original creation-time behavior.

GitHub Actions run 48380875123: PASS (25.5, single). The replacement with identical DDL passed the old parameterized lock; the successful serial CREATE/DROP/CREATE trace let History identify a new defining statement with no original placeholder expression. Rename was identifiable in the trace and visible as removed/added names in the catalog. Disabling log_queries for one CREATE left two catalog objects but only one observed successful CREATE after flush. These results falsify both inference of external author intent from equality and unconditional trace completeness. A schema-owned logical-name/address binding contract is distinct from native migration provenance.

### Cluster corpus round trip (partial result)

Run the existing migration-free corpus probe for ON CLUSTER on 26.3, the common supported release for clustered Langfuse and Uptrace. Compare the initiating source to the restored database and to source/target catalogs on every other replica. Keep the project input free of migration files. This checks replicated deployment of the schema snapshot, not capture completeness of distributed DDL logs, data equivalence or all cluster configurations. The four-replica Replicated database (GitLab corpus, also requires 26.3) is a separate subsequent experiment; do not launch both environments in parallel.

GitHub Actions [48381904731](https://github.com/GChernikov/ModHouse/actions/runs/48381904731), 26.3 image tag (exact patch not logged), cluster, one shard/two replicas: Langfuse clustered PASS, 16 objects, both replicas of source and target match. Uptrace clustered FAIL at the comparison of initiating source against the second **source** replica (line 75): only source [tracing_data], no other differences. The initiating source/target comparison already passed; target second replica was not reached. This is a counterexample to assuming homogeneous source topology, not yet evidence of a restore failure. The existing corpus marks tracing_data (Merge engine over a regex) opaque; that declaration does not imply local-only placement.

Next narrow diagnostic: Uptrace only, log exact server version, compare source topology, target topology and corresponding replicas independently, and report tracing_data presence/engine without raw DDL. Retain strict failure on any mismatch; do not exclude the object or declare success by weakening equivalence. If source placement is intentionally local, define a placement-aware contract or reject heterogeneous sources; no production change. Rechecked baseline [48370379444](https://github.com/GChernikov/ModHouse/actions/runs/48370379444) (five passes, 129 objects) and targeted [48370993097](https://github.com/GChernikov/ModHouse/actions/runs/48370993097) (both probes passed) against job logs.

Diagnostic workflow attempt [48383986225](https://github.com/GChernikov/ModHouse/actions/runs/48383986225) failed before the diagnostic because the workflow file introduced in 8ce02e4 was malformed (the test regex and teardown lines were corrupted). Repaired in 78a72f3 with a literal, quoted Go subtest filter and one teardown step; retained cancel-in-progress: false. Only the Uptrace clustered subtest is selected. Do not launch another workflow until this corrected run is resolved. The previous observed topology mismatch remains unresolved, not a confirmed restore defect.

Corrected diagnostic [48388325789](https://github.com/GChernikov/ModHouse/actions/runs/48388325789), ClickHouse 26.3.77.6, confirmed a placement fidelity failure. Source topology: 9 matching, tracing_data only on initiating replica. Target topology: 10 matching, no differences. Corresponding second replicas: 9 matching, tracing_data only on target. The object is Merge; it is present on source replica 0 and both target replicas. The existing dump/install path therefore broadens placement, despite a passing comparison on replica 0. Intentional versus accidental asymmetry in the original external migrations is not established. For an initial homogeneous-schema contract, reject such a source before generation rather than silently broadening or excluding objects. A more general placement model is a separate feature, not yet justified by evidence. Keep the failing Uptrace probe as a regression/counterexample.

### Replicated database corpus (next experiment)

Run only GitLab on 26.3, with two shards and two replicas per shard, reusing the existing migration-free corpus and strict replica comparisons. Its fixture is a pinned SQL schema from a project whose migrations are Ruby; this is not a test of the Ruby process itself. Compare every source and restored replica. Do not run a second topology concurrently. A pass would establish another supported topology for homogeneous schema generation; not guarantee arbitrary cross-shard placement, distributed query-log coverage or original migration semantics.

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
