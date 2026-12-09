# Migrator-independent schema extraction

Status: exploratory; no production behavior changes. Supported standalone baseline, explicit bindings, and two history counterexamples passed; repeat-dump probe passed; external process probe passed; lifecycle and log coverage probes passed; cluster placement counterexample confirmed; Replicated database probe passed; independent architecture candidate documented; reconciliation prototype passed; restore gate and masked dictionary probes passed; module scope probe passed; baseline research complete, architecture decision proposed.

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

GitHub Actions [48389007932](https://github.com/GChernikov/ModHouse/actions/runs/48389007932): PASS, ClickHouse 26.3.77.6, Replicated database, two shards/four replicas. GitLab restored 216 objects, with no differences in initiating source/target, source topology, target topology or corresponding replicas (216 matching per comparison). Seven dictionary passwords were supplied separately by the fixture. The successful corpus total is 361 objects (129 standalone, 16 ON CLUSTER, 216 Replicated); Uptrace placement remains a counterexample. The upstream [pinned Uptrace migration](https://github.com/uptrace/uptrace/blob/060d1cf0d50b5e6f98db7b20f75bb88133dc9572/pkg/bunapp/chmigrations/20241217084444_tracing_data.up.sql) creates tracing_data with ENGINE=Merge and contains no ?ON_CLUSTER marker. Our corpus adapter replaces the marker where present; it cannot make this migration distributed. This explains the source asymmetry without establishing the upstream author's intent or running the original migrator binary.

### Architecture candidate after baseline experiments (not implemented)

Separate the **schema-owned binding contract** from native migration provenance. A binding is explicitly authored for a module/object/address in the model; it is not an inferred property of an external migration statement. Preserve that binding if compatible and its expansion matches the current source. A newly literal-valued external CREATE with identical DDL does not revoke a model binding under this contract. An incompatible engine/address, changed visible value, removed binding target or ambiguous rename must yield a diagnostic or require an explicit model edit. Do not silently guess from equal values. A deleted object with no authored bindings can be removed from the candidate snapshot. A rename with authored bindings needs an explicit transfer/removal decision; trace evidence may assist but does not infer intent. Prioritize a homogeneous topology contract; preflight all configured nodes and reject inconsistent placement rather than generalize ON CLUSTER from one node.

Proposed independent pipeline:

1. Accept a quiescent, caller-provisioned source database (A) after a successful external migration command, or a live catalog for dump mode. Define managed module ownership and a common include/exclude scope for extraction and all proofs; refuse unmanaged required dependencies unless declared external. Do not require an executable migration command, source filesystem, or version table for the core operation.
2. Collect server facts (including all replica catalogs where applicable) and canonical DDL. Use previous schema files to recover explicit bindings by semantic address, not as an authoritative copy of current structure.
3. Apply prior bindings, explicit new bindings and conservative portable defaults for new slots; reserve all existing parameter names before allocation. Treat masked values as required or unverifiable; never persist recovered secrets. Reject mismatched or unsupported bindings; preserve unchanged files only when their expanded DDL and lexical bindings agree with the verified candidate. Make generated artifacts deterministic.
4. Supply catalog-omitted creation facts (e.g. CREATE-only settings and RMV EMPTY) from a validated explicit model declaration or trustworthy captured trace, where available. Define the limited snapshot semantics separately from preservation of original creation-time behavior. If a required fact cannot be established, fail with an actionable diagnostic rather than claim a universally faithful dump. A complete serial trace may support the existing History machinery, but it is not an unconditional authority, and external expanded SQL is not the source of bindings.
5. Generate candidate schema files and lock, with an explicit schema-only revision contract not falsely based on native LastMigration. Restore to clean scratch B using existing lock-based installation; compare actual canonical DDL, dependencies/fires, topology and expanded lock against the scoped source; reuse graph/order proof where possible. Never publish partial or unverified artifacts. Test multiple variable profiles to establish portability for supported cases; a single-profile proof proves only that profile.
6. For external migrations, the user's CI runs its chosen migrator in a clean A and uses the same verification independently of deployment; native migration execution can remain an optional adapter. No promise of data migration reproduction or replacement of external version bookkeeping.

#### Source-code inventory (gross physical lines, not deletion estimate)

Pinned research base 2c8e9b6c85f31fa912822b13451e87c5b883a255. Counted fetched source files, including comments and blank lines; tests excluded from this inventory.

| File | Lines | Implication |
|---|---:|---|
| internal/engine/refresh.go | 771 | Replace independent orchestration; isolate native BaseFS/replay checks and native provenance logic. Keep or relocate shared helpers, validation and omitted-fact handling. |
| internal/sqlfile/history.go | 562 | Native source provenance stays relevant to native refresh and optional executed-DDL history; not required for independent model-owned bindings. Audit shared consumers before deleting. |
| internal/engine/dump.go | 405 | Keep catalog, canonicalization, ownership/scope, file/lock construction; replace provenance branch with independent binding reconciliation where appropriate. |
| internal/engine/portable.go | 125 | Keep classifier/secret policy; add stable naming and explicit binding reconciliation, including unquoted numbers and composite expressions. |
| internal/ddl/bind.go | 71 | Reuse address binding; current API already tested for schema+lock. |
| internal/engine/proof.go | 252 | Reuse install and proof; adjust scope, revision, all-node comparison and proof diagnostics. |
| internal/engine/scratch.go | 196 | Keep scratch creation/variable overrides; external A does not need native BaseFS/history replay. Native check and rollback may still need existing paths. |

refresh.go and history.go total 1,333 physical lines. That is a region affected by the architecture, **not 1,333 removable lines**. Keeping the native migrator and its current refresh guarantees will retain much of this code; adding an independent path could increase net LOC. Removing the native migrator is a distinct product decision. Do not report a percentage saving until a branch-level dependency audit and an actual prototype diff (production Go lines, test lines, new/deleted separately).

Next implementation experiment: a research-only reconciliation/proof path using existing primitives, with one targeted standalone suite for retained expression after ALTER, missing address, changed source value, explicit removal/rename, and automatic variable name collisions. Compare its net code and behavior with the native path; do not change the production CLI or remove native guarantees yet. The existing targeted workflow stays unchanged in this iteration; no new CI run needed for this documentation/inventory.

### Research-only reconciliation prototype (passed)

The new file internal/engine/independent_reconcile_research_test.go (integration, corpus, research) contains an isolated reconciliation helper and a standalone test. It reuses the raw and portable dumps, DefinitionPlaces, ScanAt, ScanRefs, Bind, and the existing source lock check; a failed validation returns no candidate. It copies the mutable candidate inputs, reserves previous parameter names and caller variables before allocation, takes authored expressions from the previous schema rather than migration text, checks for incompatible kind/engine/source, refuses missing authored objects/addresses, and applies automatic suggestions only to newly discovered objects. Existing literal addresses are deliberately not parameterized automatically; this allows an explicit model edit to remove a binding. This is a policy to evaluate, not an approved product contract.

The test combines ALTER ADD COLUMN with an existing parameterized TTL, adds a Kafka object whose normalized name collides, checks repeat-dump file/lock stability, restores under a changed TTL/topic profile, refuses a changed visible topic value, refuses removal of a bound TTL, accepts explicitly edited removal, and refuses an unacknowledged rename. It does not implement explicit rename transfer yet. The prototype uses two catalog dumps on a quiescent source, one module, no hidden values or creation-only facts; it is not a full snapshot/atomicity, scope, cluster, secret or proof implementation. The source-lock check is a gate, and the target installation is a separate test proof, not an integrated pre-publication gate. The helper does not publish artifacts. Do not infer net production LOC savings from this test-only code.

Run only TestResearchIndependentReconcile on ClickHouse 25.5 standalone; prior replicated job completed. Results pending. No production changes.

GitHub Actions [48391072295](https://github.com/GChernikov/ModHouse/actions/runs/48391072295): PASS (25.5 standalone, exact patch not logged). All reconciliation cases passed, including repeat stability, changed profile restore, incompatible value/address refusal and explicit removal. The helper remains test-only.

### Restore proof gate and masked dictionary (passed)

TestResearchIndependentProofGate composes researchReconcile's validation callback with source lock check, installation in clean scratch B, target lock check and Diff. A catalog-only LowCardinality(UInt8) CREATE can lose the required creation-only setting while its source lock still passes; the integrated gate should return no candidate on failed restoration. Supply that single creation fact explicitly in the synthetic candidate and rerun the same proof. This is not a general creation-fact inference mechanism.

TestResearchIndependentMaskedDictionary isolates the credential contract using existing portable dump and explicit source.user binding, a database-qualified dictionary QUERY, a required masked password, separate environment values and a dictionary lookup after restore. Test whether the source lock accepts both correct and incorrect supplied passwords: masked equality must not be advertised as proof of secret equality. This probe does not extend researchReconcile to handle secrets; that helper still refuses masked objects. A production contract should report unverifiable fields and require out-of-band values or a separate functional check. No secrets should be copied into generated files or diagnostics.

Placement refinement: existing internal/engine/verify.go already supports replicas: one and replicas: one_per_shard in addition to the default all-replicas policy. Reuse explicit placement policies where applicable instead of requiring every object to be present everywhere. The strict homogeneous corpus experiment remains useful; a placement-aware independent proof must validate declared placement and reject unexplained asymmetry. We have not yet tested the Uptrace object with an explicit placement declaration.

Run these two probes in a single standalone 25.5 job. No production changes.

GitHub Actions [48391740046](https://github.com/GChernikov/ModHouse/actions/runs/48391740046): PASS, 25.5 standalone. ProofGate confirmed that source lock equality alone accepted the catalog-omitted creation setting, the clean restore rejected it, and the explicit setting restored successfully with full visible schema equality. MaskedDictionary confirmed successful portable restore with supplied credentials and a database-qualified QUERY, a functional dictGet, and source lock acceptance of an incorrect password. The reconciliation helper itself still refuses masked values. These tests do not prove arbitrary creation facts, hidden secret equality, or data migration equivalence.

### Multi-module ownership and scope (passed)

TestResearchIndependentModules creates four application objects across core/reports, one dependent view, and an external migration journal in a single scratch database. The current dumpOwners/dumpObjects code gives priority to prior declarations, accepts an explicit owner map, and selects by prefix and positive object patterns; a new object without a declaration or owner can appear in both unprefixed module dumps. The fixture tests that ambiguity directly, then uses explicit Owners and Objects, depends_on and a shared variable reservation map to stage both candidates. Per-module portable allocation can produce the same normalized name for distinct objects; reserve names globally. The prototype defers source validation during staging and runs a combined source lock check, target install and lock check, and full Diff with only the explicitly named journal permitted as a source-only object. A functional view query checks the dependency; adding a new unexpected source object must invalidate the proof. This is a controlled fixture, not a general scoped Diff/check API, global prior-binding reservation implementation or production module reconciliation contract. A failing source lock check would identify another scope gap. No artifacts are published.

Run only TestResearchIndependentModules on 25.5 standalone, one CI job. After this probe, prioritize the final decision record and dependency/LOC audit over an open-ended expansion of fixtures. Explicitly separate remaining production implementation work (masked bindings, creation-fact contract, shared scope and placement, proof/publication) from demonstrated feasibility. Do not delete native refresh or claim a net reduction without a replacement diff.

GitHub Actions [48392664146](https://github.com/GChernikov/ModHouse/actions/runs/48392664146): PASS (25.5 standalone; exact patch not logged). Both unprefixed module dumps selected unowned objects until given explicit ownership and scope. The two independent portable allocations collided; shared reservation produced distinct variables. The staged combined project passed source lock validation, clean install and target lock validation. The full diff showed only the explicitly excluded external journal; a functional cross-module view read the inserted row; adding an unexpected source object invalidated the proof. This does not implement a generic scoped comparison API, full dependency closure for arbitrary exclusions, or reservation of names in all previous modules before allocation.

## Research decision record — proposed, not production approval

Detailed implementation specification and acceptance gates: [INDEPENDENT_SCHEMA_IMPLEMENTATION.md](INDEPENDENT_SCHEMA_IMPLEMENTATION.md). Research is complete; this proposal does not authorize production refactoring.

**Recommendation:** extract a common schema-artifact generation and verification core with an independent, catalog-driven source path and schema-owned bindings. Keep native refresh and native migration execution initially. The independent path is technically feasible for the demonstrated contract; it cannot promise automatic preservation of placeholder expressions from arbitrary external migration source. Replacing the native path with it would change the parameter ownership contract, not merely refactor implementation. Do not make that breaking decision implicitly.

### Evidence and boundary of the recommendation

- The migration-free corpus restored 361 objects in seven successful project/topology cases: 129 standalone (five), 16 ON CLUSTER (Langfuse), 216 Replicated database (GitLab). The Uptrace counterexample proves one-node equality is insufficient to verify placement. The actual upstream SQL lacks ?ON_CLUSTER. Existing explicit placement policies (all, one, one_per_shard) may solve it, but placement-aware extraction/proof is not yet demonstrated. Do not claim all clustered models are supported.
- An external procedural program can provision the source, without supplying any migration source, language or journal to the generator. The caller owns data migration and execution success. A journal exclusion must be explicit; unexpected objects are errors.
- Equal concrete values do not imply equal parameter identities. The reconciliation prototype preserves old schema-owned expressions, allocates new names, catches changed/missing bindings and passes repeated generation plus alternate-profile installation. The prototype covers visible supported scalar slots only. Native provenance can still recover migration-authored expressions and track lexical writes and renames that the independent path cannot.
- A clean restore is a required gate. Catalog equality alone cannot detect missing CREATE-only settings. RMV EMPTY is a separate semantic issue: even a successful restore/diff may not prove original initial-refresh behavior. Require an explicit fact or trustworthy capture when original creation semantics are promised; otherwise document the narrower snapshot contract. query_log is optional evidence, not a reliable complete provenance stream.
- Hidden credentials require caller values and explicit reporting that equality is unverified; functional dictionary access can be tested separately. Do not mistake passing masked lock or Diff for credential equality. Neither visible DDL equality nor schema restore proves data equivalence or production deployment safety.

### Proposed contract and workflow

1. External workflow: caller runs its migrator against fresh disposable A (initially full replay); ModHouse receives A, previous model and source variable values, plus deterministic scope/ownership and placement declarations. The generator does not invoke a particular migrator or own its history. The native adapter may provision A itself. A live-database dump must be read-only; any mutating validation runs only against isolated scratch databases with safe external integrations.
2. Build a single scoped catalog/graph snapshot. Classify every managed object into exactly one module, resolve known dependencies and explicit exclusions; reject ambiguous/unassigned managed objects and unexplained placement. Preserve all explicitly declared prior variable names across modules before allocating new ones.
3. Reconcile by module/object/address, check engine/source compatibility and source-expanded values, retain existing literal decisions, allocate conservative automatic defaults for new slots under the approved policy. Require an explicit edit for missing authored bindings, moved objects, unsupported addresses or changed values; do not infer a rename or sharing from equality. Handle DB variable, composite values, numeric slots and masked values according to their distinct rules.
4. Merge required creation facts from explicit model declarations or a separately validated executed-DDL trace. Reuse server-derived canonical DDL, generated-file transforms, lock construction, dependencies and class rules. Define schema-only revision/currentness separately from native LastMigration; do not remove or weaken the existing migration checkpoint used by native install.
5. Stage all modules in memory, validate candidate files and expanded lock against A, restore them in clean scratch B, compare scoped catalogs and declared placement, and perform the existing graph/order proofs in disposable databases. The current proveGraph is more than ReadGraph: it performs graph/cycle validation and DESCRIBE, RMV, dictionary and data-flow probes; markEmpty uses history/schema facts. proveOrder actually drops objects in reverse executed installation order with referential checks. Preserve these guarantees or explicitly declare a weaker contract. Do not run proveOrder or the mutating graph probes on a user's live source. Use a disposable A/B (or extra scratch when required) and preserve the snapshot before mutating it. No publication on any failed gate.
6. Publish schema and lock together only after successful validation; implement deterministic writes, stale artifact deletion and failure/rollback behavior. In external CI, regenerate/compare against committed artifacts using the caller's migrator and source profile. Native check continues proving base + migrations == committed model. Do not introduce a new migration execution mechanism into the independent core.

### Implementation boundary and LOC audit

The existing core is the starting point, not a new tool written from scratch. Checked the actual source at the research base: RefreshSchemas in refresh.go invokes installScratch, sqlfile.History, proveGraph, dump, proveWritten and proveOrder. The native history-dependent branches in dumpTables call historyFile, unchanged, checkFileBindings and checkOutputBindings; historyFile handles complete CREATE reuse, hidden values and omitted creation facts. These are not all dead code after the new mode is added. proveGraph in graph.go (265 physical lines) mixes migration-origin diagnostics/markEmpty with reusable server probes; separate those concerns, do not remove the probes. proof.go (252 lines) and dump.go (405 lines) are mostly shared infrastructure but need scoped and placement-aware adaptations; scratch.go (196 lines) contains native replay and rollback logic also used outside refresh. Keep existing migration/install APIs and rules unless independently justified.

The research reconciliation helper occupies lines 27–142 (116 physical lines including separator) of a 298-line test file. It is a lower-bound experiment, not a production replacement. The 771-line refresh.go plus 562-line history.go (1,333 lines) remain the affected region; the research branch has removed zero production lines. A common core plus both modes may initially increase production LOC. An exact net reduction needs a production refactor diff and a full call-site audit, including shared lexical helpers and proof paths. Do not promise a numerical saving before that exists.

### Suggested implementation sequence (requires separate production task)

- Phase 1: extract a shared artifact/proof pipeline with behavior-preserving native adapter and regression coverage. Keep public CLI and lock format compatible. Separate graph probes from provenance-only validation and make destructive operations explicitly scratch-only.
- Phase 2: introduce opt-in independent generation from caller-provisioned A, initially full replay by caller, with previous schema-owned bindings, explicit ownership/scope, global name reservations and source profile. Define schema-only lock revision/currentness and error reporting. Add masked credentials, creation facts and declared placement as first-class validation policies before claiming production parity.
- Phase 3: run the independent flow through the same graph/install/reverse-order proofs, compare native and independent paths on supported corpus/topologies, test new/removed bindings, RMV initial behavior, scope omissions, collision stability, and explicit placement. Audit reference confirmation and lock/order compatibility; measure new/deleted production and test LOC separately.
- Phase 4: make a product decision on whether to retain both modes, change the default native parameter contract or retire native source provenance. Keep native migrator optional; do not remove it as a prerequisite of independent generation. Consider base-snapshot optimization only after the full-replay workflow is proven.

**Research exit:** baseline feasibility and its principal limitations are documented. Stop expanding isolated fixtures by default; remaining work is a bounded implementation/refactoring effort rather than a reason to run more research CI. No production changes or new CI run in this decision-record iteration. Open implementation risks: schema-only revision, explicit creation-fact and hidden-value policy, integrated multi-module/scope/placement validation and safe graph/order proofs, dependency/LOC audit. This proposal is not approval to modify main, open a PR, remove native behavior, or start a production refactor automatically.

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
