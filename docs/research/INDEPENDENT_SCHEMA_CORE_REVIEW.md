# Independent schema core: implementation checkpoint

Reviewed feature commit: 322f6a977ca01029563efe6942404a395d172676.
Baseline main: 2c8e9b6c85f31fa912822b13451e87c5b883a255.
This is a review, not a production release or an approval to remove native migration provenance.

## Actual branch delta

GitHub compare reports 1,370 additions and 3 deletions in production Go, net +1,367. Test Go additions: 2,091. The four independent production files contain 1,333 physical lines (851 + 132 + 280 + 70). Existing refresh.go and sqlfile/history.go are almost entirely retained. The implementation demonstrates an independent source adapter, but does not yet demonstrate a simpler codebase.

## Evidence and blockers

- Standalone and Kafka structural proof: run 48487760697 passed. No real broker delivery was tested.
- Homogeneous Atomic and multi-shard replicated tables: run 48491326729 passed.
- Replicated database research: run 48492025307 passed (one conditional native subtest skipped).
- Replicated database implementation: run 48492828426 failed because the cluster inventory counted 8 entries for 4 hosts. Static/dynamic cluster separation was implemented at 50434bb389b7ca4f3c6454e2665c58cc3e8b81ac; no subsequent run has been observed. Its correctness is not established.
- Corpus admission and new local storage admission are implemented as tests/code but not executed. The earlier 361-object research round trip used a different path and cannot be counted as independent production admission.
- CI branch 76735e7bd69f46837ba0261c432e2d80a3526476 has the cluster fix, not the latest feature or corpus tests. Do not infer the status of one branch from the other.

## Review findings before public use

1. Masked values: DiffReport.compare in diff.go returns Matching when canonical strings are equal, including identical hidden placeholders. The dictionary-only path skips proveGraph because hasViews is false. Required credential bindings in Dump.Portable are not a functional check of the supplied credential. Report masked equality as unverified independently of visible schema equality; test correct and incorrect dictionary credentials without exposing secrets. Do not claim full secret or data equivalence.
2. External execution boundary: independentViewScope rejects known external graph references, but proveGraph invokes DESCRIBE, refreshes and flow probes. TableFunctions is populated by a server probe after installation. The lexical refusal map in sqlfile/refs.go is not a universal external-resource policy. Until an enforceable execution boundary is specified, require a disposable, externally isolated environment for all independent proof, not only Kafka. Test external table functions and scheduled refreshes in a controlled fixture before relaxing that contract.
3. Scratch and state ownership: installStaged takes an externally supplied factory and calls its cleanup even on preflight failure. The factory must return a fresh exclusively owned database, including all participating replicas; it must never return a production/source database or a cleanup that affects it. Catalog emptiness is not proof of ownership. Validate distinct identity as early as possible; audit default state-engine paths even for clusters without replicated application tables. Do not assume all Keeper resources are isolated just because application table paths differ.
4. Placement: the current homogeneous cluster catalog intentionally rejects non-uniform placement, views, dictionaries and most engines. The pinned Uptrace counterexample is still a refusal, not a supported placement policy. Preserve explicit placement contracts; never flatten a heterogeneous source into an ON CLUSTER deployment.
5. Diagnostics: first-error admission obscures subsequent restrictions. Retain complete corpus engine inventories and distinguish a successful diagnostic test from a successfully admitted project. Do not change allowlists solely to make diagnostic tests green.

## Consolidation proposal

Keep separate source preparation and binding policies, not duplicate verification algorithms.

- Native adapter: base/ref validation, migration replay, History, native binding provenance and revision semantics.
- Independent adapter: external source, model-owned bindings, explicit creation facts, ownership and exclusions, no invented migration checkpoint.
- Shared artifact pipeline: snapshot/dump, canonical DDL, address binding, lock generation, staged installation, verification, graph and order proof. Make proof scope and topology explicit; native selected-module closure and independent complete-project scope are different. Preserve the existing native diagnostics and proof obligations.
- Topology proof: separate catalog/placement, physical replication identity and DDL-log checks. These are necessary evidence, not independent-only copies of migration history. Integrate with existing verify/placement mechanisms only where semantics match.
- Keep policy narrow until corpus results justify expanding it. The shared local storage admission function intentionally does not accept every engine ending in MergeTree.

## Ordered acceptance gates

A. Re-run the Replicated database regression at the cluster-fix commit. Record exact version/topology, all pass/fail/skip and actual source/target identities. Keep fixes separate from local-storage changes.
B. Run standalone regressions at the latest feature commit, including LocalStorage and LocalStoragePolicy. Run IndependentCorpusAdmission with integration,corpus tags on 25.5 for Umami and Trench. Record admission, first refusal, engine inventory, object count, scratch attempts and repeat stability. No claim of upstream migrator binary execution.
C. Expand diagnostic coverage to the remaining pinned corpus projects before generalizing engines, views or placement. Record full-model admission rather than summing objects in refused projects.
D. Close proof-boundary and masked-value reporting gaps. Extract common artifact/proof operations using observed duplicate responsibilities; regression-test both adapters. No broad replacement or removal of History until a dependency audit and native corpus proof show that its semantics are preserved.
E. Report net Go delta (production/test separately) against this baseline and against main. Only after actual reduction and verified behavior decide whether independent mode should replace or complement native refresh. Public CLI and publication semantics are separate design decisions.

No new production behavior in this checkpoint. No workflow launch or main modification.


## CI operating procedure (2026-12-10)

Gate A passed: run 48498209788 (five top-level tests, one conditional native subtest skipped). The static/dynamic cluster collision fix is verified.

CI uses a permanent workflow on ci/independent-schema-core as of 42019c6f0c22903999ab8e41f16775edfd2e01dd. Synchronize reviewed code and tests first. When the previous run is complete, commit a change to ci/independent-schema-request.txt on that branch: first line is a fixed profile, second line is a fresh request identifier. Ordinary source commits do not trigger it. The workflow accepts only standalone-corpus (25.5 single), atomic-cluster (25.5 cluster), atomic-sharded (26.10 cluster), replicated-database (26.3 replicated). Do not pass arbitrary shell arguments or secrets through the request. Read the run for the request commit, then inspect logs, distinguishing CORPUS_ADMITTED from CORPUS_REFUSED. No full matrix or parallel research runs by default.

Initial standalone-corpus validation is run 48502038763; its result is not yet known. The workflow also declares workflow_dispatch, but manual dispatch requires a workflow present on the default branch and a supported dispatch client. Neither is currently established for this branch-only workflow. Main is unchanged.
