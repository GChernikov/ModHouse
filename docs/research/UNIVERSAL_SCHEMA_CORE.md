# Universal schema core: revised direction

Decision after the standalone corpus experiments: optimize for a simple, universal and reliable schema generator, not for the length of the engine allowlist. Keep SQL-first and support both native and external migration sources. This is a design decision and an experiment plan, not a claim of completed implementation.

## Contract

Input: the observed catalog of a quiescent source database, explicit deployment topology and scope, and any authored bindings or creation facts that cannot be recovered from the catalog.

Output: SQL and lock that have been restored on an isolated ClickHouse instance and compared with the observed source, or a precise refusal explaining missing evidence. Never invent migration versions, infer original placeholder names from equal values, or silently drop objects.

The output proves structural equivalence within the declared scope. It does not prove original migration intent, equivalence of hidden credentials, backfill history, data equality, external system behavior or arbitrary future versions of ClickHouse.

## One pipeline

1. Read catalog and required server facts. Keep source preparation separate: native migration replay or external source supplied by caller.
2. Generate candidate using existing dump/serverFile/ddl.Transform and address-based binding. Carry authored creation-only facts. Distinguish concrete schema export from portable export: unclassified resources may be represented as explicit unresolved portability diagnostics, never as a claim that a fully portable artifact is ready.
3. Restore candidate using existing installer in an exclusively owned, disposable, isolated environment. Never execute proof on the source or an arbitrary production-connected scratch DB. Enforce resource isolation before creating objects; require appropriate network, storage, credentials, Keeper and server-level isolation. A caller assertion is not evidence that an unknown engine is safe in a shared environment.
4. Compare normalized catalogs, object universe and required topology facts. Check lock and bindings. Mark hidden or unobservable facts as unverified. Recheck source drift and publish nothing on failed required proof.
5. If needed for the chosen deployment contract, prove graph, data-flow and reverse order. Distinguish structural schema validation from behavioral testing; a failed optional behavioral test is not automatically a DDL mismatch. Preserve mandatory dependency/order checks that the installer needs. Do not weaken existing native guarantees.

## Remove artificial admission rules

The existing independentEngine and independentLocalStorage predicates are temporary research boundaries. Do not keep adding individual local engines or duplicate source/target MV endpoint checks merely because a corpus uses them. Derive restrictions from the proof obligation, not a list of familiar engine names.

For a concrete catalog roundtrip in a genuinely isolated standalone server, try the existing dump/install/compare path without an independent engine allowlist. Do not silently change the public contract of portable dump or native refresh. Keep special handling only when there is a concrete missing fact: hidden values, creation-only clauses, physical topology/replication identity, unsupported dependency resolution, external effects or deployment scope. Use the existing lexical scanner and server facts instead of introducing a second SQL parser.

For replicated deployments, catalog equality alone is insufficient: compare placement and logical replication grouping, verify distinct Keeper identities, and enforce the isolation of state tables as well. A shared Keeper path is not acceptable merely because normalized DDL matches.

For dynamic dependencies (e.g. Merge), do not guess the referenced objects. Determine whether the existing installer can establish a reproducible order or explicitly report why it cannot. An external migration journal is a scope decision, not necessarily an unsupported engine.

## Next experiment, before replacing production code

- Run the same pinned standalone corpus using the existing concrete dump/install/compare path and independent path, with isolated fixtures and identical source scope. Record stage of refusal rather than just engine name.
- Include TinyLog, Merge and the existing MV variants. Separate unsupported portability facts, installation order, graph/behavior probes and actual DDL mismatch.
- Use existing regression corpus to protect native semantics. Keep the current feature implementation as a comparison baseline; do not add a third production pipeline.
- Extract the common operations, remove redundant engine/endpoint predicates only after their safety obligations have a replacement, and measure net production Go LOC and test outcomes. Prefer deleting code over extending allowlists.
- Preserve all confirmed source/target isolation and no-partial-result guarantees.

## Evidence at decision

Run 48502834883: Umami 14 and Trench 6 admitted with byte-stable repeat; Highlight 83, Plausible 16 and Uptrace 10 refused at engine filter. Run 48504595441: new SummingMergeTree/VersionedCollapsingMergeTree integration passed; Umami repeated successfully; Plausible still refused TinyLog. Highlight, Uptrace and Trench corpus acquisition failed with HTTP 403 on GitHub tree API, so no fresh compatibility verdict is possible for them. The cause of HTTP 403 is not confirmed; the permanent workflow no longer supplies the previous GITHUB_TOKEN environment variable. Stabilize pinned corpus acquisition before judging a refactor. No new engine additions until this experiment establishes the need.

## Acceptance

Fewer independent-specific restrictions and less production code than the current feature baseline, with explicit evidence for the remaining restrictions. No regression in native refresh, the proven corpus projects or topology/isolation tests. Report fully verified models separately from structural-only results and refusals.
