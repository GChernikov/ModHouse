# Independent schema core — implementation proposal

Status: proposed for review, not approval to change production behavior.
Research base: 2c8e9b6c85f31fa912822b13451e87c5b883a255.
Evidence: [MIGRATOR_INDEPENDENT_SCHEMA.md](MIGRATOR_INDEPENDENT_SCHEMA.md), decision record at 89a3041152ca2d325c980514e42263795e83ae1f.

## 1. Goal and non-goals

A caller can provision ClickHouse A using any migrator and obtain a deterministic, parameterized, verified schema artifact (schema/ plus schema.lock), without exposing the migrator's source, file layout or version journal. Preserve the existing SQL-first model, architecture rules, tests and native migration workflow. Share the artifact-generation and proof machinery rather than creating a second independent implementation of them.

This is not a schema diff generator, a new migrator, a universal DDL history recorder or a data migration engine. Do not claim recovery of original placeholder expressions, arbitrary creation semantics, secret equality or data equivalence from a catalog. Do not retire native provenance without a separate product decision.

## 2. First implementation boundary

- Begin from current main in a separate implementation branch after review; port the research tests selectively. Do not merge the research workflow/commits into main as production code.
- First milestone: behavior-preserving internal extraction. No changes to CLI, configuration, lock version or native artifact bytes. Existing error semantics, native base replay, migration ownership, native parameter preservation and native consistency remain.
- Second milestone: opt-in independent generation and verification. Initially full external replay in a caller-provisioned disposable source; all managed modules in that source use the independent contract and have no native migration files. Do not mix native and external deployment histories within a module or invent an external migration number. A live read-only dump remains a separate operation.
- Current lock version 6 has Migration int64 (omitted when zero). For the initial independent mode, evaluate retaining that format with no migration checkpoint and a separate explicit mode contract; fresh installation must not imply adoption or execution of external migrations. Native lock currentness, bootstrap state and pending migration selection must remain unchanged. External currentness is established by rerunning the external migrator and proving the result against committed artifacts, not by comparing migration timestamps. Any durable configuration or lock change beyond this minimal boundary needs an explicit design decision.
- Defer arbitrary heterogeneous topology discovery, mixed histories, automatic external runner invocation, external journal translation and base-snapshot optimization. Existing declared placement policies must be respected or explicitly rejected as unsupported in the independent mode, never silently flattened.

## 3. Extraction seams (internal design, not public API)

Use existing engine/project/ddl packages. Avoid a new package or interface per operation unless dependency direction requires it. Proposed internal inputs below describe responsibilities rather than prescribed Go identifiers.

| Existing location | Extract/reuse | Keep native-specific |
|---|---|---|
| engine/refresh.go: RefreshSchemas, checkModeled, checkBase | Shared orchestration after source preparation | BaseFS, migration validity, lexical source provenance, native diagnostics |
| engine/scratch.go: installScratch, ForScratch | Scratch factory, database-variable override, cleanup | Native replay, AfterBase, AroundMigration, rollback |
| engine/graph.go: proveGraph, markEmpty | Catalog graph, cycle/class validation, server probes and lock reference facts | Missing-file vs ran/gone diagnostics and provenance selection of EMPTY |
| engine/dump.go: dumpFacts, dumpTables, serverFile | Snapshot and canonical DDL, ownership, file paths, lock construction and transforms | Native unchanged/historyFile strategy |
| engine/portable.go, ddl/portable.go, ddl/bind.go | Classifier and address binding; global reservation; secret-safe representation | Native binding derivation stays with native adapter |
| engine/proof.go: proveWritten, installWritten, proofDrops, proveOrder | Candidate staging, restore/diff, lock equality and reverse order checks | Native edited-without-migration diagnostic and migration checkpoint |
| sqlfile/history.go | Shared lexical helpers where already used | Native statement-origin tracking; optional concrete trace interpretation |

Stage the extraction as small mechanical commits. First separate source preparation from artifact/proof work, then split origin-specific checks from graph probes. Do not introduce a second canonicalizer, parser, dependency resolver or installer. No test-only callback that can bypass verification in a production entry point. Audit all callers of extracted helpers, not only RefreshSchemas; graph and history helpers are used for more than one responsibility.

## 4. Independent generation contract

### 4.1 Source and scope

Require a successfully provisioned, quiescent, disposable A for refresh/verification. The caller owns exit-status checking, isolation, server settings and credentials. An ordinary live dump must remain read-only; do not run probes, INSERT, REFRESH or DROP on the live database. Mutating proof needs an explicitly disposable environment. Fail closed if the safety preconditions cannot be established; never infer scratch safety from a database name alone.

Take one logically consistent catalog snapshot for all modules (or detect changes and refuse); validate source/target scope against the same object universe. Do not allow exclusions to hide unexpected objects. Every managed object has exactly one module owner: prior declarations, unambiguous configured prefix or explicit ownership. Reject conflicts/unassigned objects, duplicate names and stale declarations with actionable diagnostics. External journal exclusions are explicit and cannot exclude a required managed dependency. Declared external dependencies must be accounted for consistently in proofs.

Topology: validate catalogs/placement across the configured nodes. Use existing all/one/one_per_shard declarations. A declared local object is not the same as an unexplained missing replica. Reject unsupported placement rather than generating ON CLUSTER blindly. Require a settled DDL state before capturing distributed catalogs.

### 4.2 Model-owned bindings

Previous schema/ is a binding declaration, not the authoritative source of current structure. Recover supported expressions via DefinitionPlaces and envsub; check malformed/unsupported placeholders, object kind, engine and dictionary source. Use the database variable rules already supported by dump; do not add expression syntax.

Identity is module + logical object + semantic DDL address. Prior model expressions remain authoritative across equivalent DROP/CREATE; equal visible values alone cannot create/share bindings. Reserve every prior variable name across ALL modules (including user-supplied variables) before new allocation. Deterministic assignment, no reassigning existing names. Reuse PortableOf for conservative new-object suggestions. Initially do not auto-parameterize existing literal addresses, even after explicit binding removal; any different policy is a separate decision.

Apply bindings to the candidate file and canonical lock with Bind, using existing masking rules. Compare expanded source values through the canonicalizer. Reject incompatible/missing slots and mismatches without leaking values; explicit author edits are allowed to resolve them. A removed unparameterized object can disappear from the candidate; removed/renamed parameterized objects need explicit acknowledgement or model transfer. No rename inference by value or name similarity. Verify file/lock consistency and expansion shape, not only lock equality.

For masked fields use a required binding with no discovered secret default and an explicit unverified-field report, not a guessed literal. Require caller input for a complete restore proof. For visible URLs that may contain credentials, reuse portable classification and redaction; do not put raw URLs/secrets in artifacts or diagnostics. Functional checks may establish that a supplied credential works in the test environment, not that it is equal to a hidden source value. The visible-scalar prototype deliberately refuses masked values; implementing this policy is part of production parity.

### 4.3 Omitted creation facts

Define which facts are required for faithful creation versus canonical snapshot equality. Existing examples: allow_suspicious_low_cardinality_types and RMV EMPTY. Support explicit authored facts through the model, or a separately validated trace if supplied. Do not default to query_log reconstruction, require full external history, or claim trace completeness. Preserve native provenance behavior for its existing path. In independent mode, if a fact is needed but unavailable, report the limitation or refuse; no silent claim of original creation semantics. In particular a passing restore/diff cannot establish whether an RMV originally had EMPTY. Decide an explicit RMV policy before promoting independent mode to parity.

### 4.4 Proof and publication

Pipeline (conceptual):

    prepare A externally or through native adapter
    snapshot A + scope + placement
    resolve ownership / graph / creation facts
    reconcile bindings and generate ALL selected module candidates
    validate source lock / file bindings / scope
    restore into empty scratch B with real lock-based install
    verify target lock + canonical DDL + fires-on + placement against A
    execute existing graph checks and reverse-order proof in isolated scratch
    return verified artifacts
    publish schema/ and lock together, or fail without publication

Reuse proveGraph's DESCRIBE, refresh, dictionary and flow probes and graph/cycle checks, not just ReadGraph; preserve reference confirmation and lock order classes. Existing proveOrder drops objects on the history database. Separate the proof input from a live source and preserve the source snapshot before any destructive checks; use disposable A/B or another explicitly isolated scratch if necessary. Respect external integrations: don't let probes consume/produce production Kafka traffic or touch live dictionaries. Retain native proof behavior in the extraction milestone.

Stage every module, validate the entire dependency closure, and publish nothing on any failure (including a late failure in another module). Require deterministic file and lock output on repeated identical inputs. Preserve unchanged paths and bytes when correctness and prior lexical bindings permit; stale managed files must be removed only as part of successful publication. Specify filesystem failure/rollback behavior (multi-file writes are not inherently atomic). Never delete unrelated files or expose partial validated candidates as completed output.

## 5. Acceptance tests and delivery gates

### Milestone A — shared core, native parity
- Existing native refresh, dump, install, base+head consistency, graph/order checks and corpus tests pass, no native API or artifact changes. Include prior regressions for CREATE-only facts, RMV EMPTY, hidden values, copy/rename and unchanged lexical bindings.
- Capture before/after production LOC (physical and nonblank/noncomment if tooling supports it), separate tests, new/deleted lines and moved code. No numeric reduction requirement for extraction alone; explicitly report duplication and unresolved native dependencies.
- No destructive proof path reachable through read-only live dump. No new runner jobs except tests justified by the changed code during development; use existing CI policy at implementation review.

### Milestone B — independent path, supported scope
- External procedural fixture; no native migration files/version journal in managed module; source replay and committed artifact verification; fresh restore, no native migration replay. External journal not copied and unexpected object fails.
- Visible binding retention after ALTER, source value mismatch, missing address, explicit removal, explicit rename/move, equal-value independence, shared explicit variables, composite string/numeric substitutions; no silent wrong binding. Reserve across modules before first allocation, including existing names in later modules. Repeat generation identical; second environment with changed values installs and passes its lock.
- Multi-module dependencies, conflicting/unknown ownership, scope omission, missing required dependency and failure after staging a preceding module.
- Hidden dictionary password required with no default, no leaked secrets, DB and QUERY reference portability, functional lookup; wrong masked password explicitly unverified. Test URL credential redaction and escaping.
- Missing CREATE-only fact fails restore gate; supplied fact works. RMV EMPTY policy tested for both initial modes; verify behavior, not only DDL.
- Source lock, target lock, graph/fires/order and placement verification. Negative tests for unexpected tables, invalid dependencies, restore errors, failed graph probe, partial publication. Verify no mutation in live dump path.
- Re-run 25.5 standalone corpus and 26.3 cluster/Replicated cases (Langfuse and GitLab); explicit Uptrace placement or actionable refusal. The research evidence covers 361 successful objects, not every model/version. Broader supported-version/topology matrix at review, not an unconditional exploratory run.

### Milestone C — decision on unification
Review actual diff and remaining native provenance consumers. Decide whether native refresh remains a separate adapter, moves to model-owned bindings by explicit migration of contract, or stays as today. Do not assume deleting native migrator follows from the independent path. If both contracts remain, report added maintenance burden. Measure net production code, duplicated algorithms, diagnostics and guarantees before approving any removal.

## 6. Open decisions before public CLI/configuration

1. Exact independent command/config surface: extend schema dump with a verified reconciliation mode, or add opt-in schema refresh from a prepared source. Avoid changing the semantics of existing schema refresh/dump implicitly. This specification deliberately does not choose a flag name.
2. External check/currentness workflow and whether future lock versions need an explicit origin/mode field. Start with no native migration checkpoint; do not fabricate one.
3. How explicit creation facts, required masked bindings and initial RMV behavior are declared in the model, and how explicit rename acknowledgements are expressed.
4. Whether all modules must use the same mode long term; scope and placement declaration semantics; treatment of external dependencies in isolated proof.
5. Product choice: migration-authored versus schema-owned parameters as the default for native users. This changes user workflow and documentation; the research does not approve breaking it.

## 7. Suggested first agent task

Implement only milestone A, from a fresh branch based on current main, with a small internal extraction and native regression tests. Produce a call-site audit, before/after diff and list of unresolved interfaces before moving to milestone B. Preserve CLI, lock format 6 and observable behavior. Do not add independent CLI, change native ownership rules or remove History in that task. This proposal must be reviewed/approved before any production refactor starts.
