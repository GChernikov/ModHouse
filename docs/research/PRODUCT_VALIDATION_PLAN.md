# ModHouse: product validation experiments

Date: 2026-12-12. Status: planned; no benchmark results yet.

## Goal

Test whether existing ModHouse capabilities solve observed problems outside BackOffice. Do not infer adoption from technical feasibility, GitHub stars, or examples of internal tooling. Prioritize portable schema export/restore and configurable SQL checks; maintain the existing migration-first workflow. Freeze broad architectural rewrites and new production features until results justify them.

## Working rules

- Use a dedicated research branch, no changes to main or deployment workflows. Pin upstream revisions, tool versions, ClickHouse versions and topology. Record commands, raw results, failed cases, and limitations. Do not change upstream projects or contact maintainers in this work.
- Start from existing corpus and CI infrastructure. Candidate projects: Langfuse, Plausible, Highlight, Laminar, Loom; substitute only with recorded justification. GitLab, RunReveal/chdump, PostHog/chschema and synch are references/alternatives, not presumed customers.
- Static inspection is not execution. Local chat container has Go but no Docker, ClickHouse binary, Docker socket or direct GitHub network access. GitHub connector and a dedicated Actions workflow are the proposed execution route; workflow permission, runner quota and successful setup must be verified. No promise of unattended research or future delivery.
- Treat third-party DDL, migrations and scripts as untrusted. Pin and inspect inputs; allowlist safe DDL, record excluded statements and dependencies; prefetch separately, use disposable ClickHouse and isolated network (no external resource writes), no production credentials, no forwarded tokens, no Docker socket or host bind mounts available to untrusted code. Reuse isolated corpus runner where suitable. Never report a reduced/sanitized model as full project coverage.
- Compare like for like: same target structure, settings, topology, version and prerequisites. Report cold startup separately; repeated measurements (at least 5 successful runs when feasible), median, range, statement counts and setup overhead; no cherry-picking. Record all failures and unsupported cases.
- All thresholds below are proposed research gates, not customer evidence. An external maintainer independently using a tool in CI is a different level of evidence and requires human outreach/adoption.

## E1. Schema bootstrap benchmark

Hypothesis: portable SQL schema provides measurable practical benefit without replacing the existing migrator.
- Inventory actual upstream migration entry points, DDL, object counts, current dump/bootstrap workflows and known pain evidence; distinguish ClickHouse from PostgreSQL.
- Compare complete native migration replay, ModHouse schema restore, straightforward SQL export/load, chdump, native BACKUP/RESTORE structure_only (where available and semantically comparable), and upstream baseline if applicable.
- Use empty disposable databases, identical server versions, and explicit normalization. Measure migration-only execution, schema generation/proof, restore, setup/configuration effort, bytes and DDL count; separate one-off and recurring costs.
- Verify target catalog and relevant dependencies; report hidden/unknown facts rather than claiming exact equality. Separate fresh installation equivalence from migration correctness on existing data. Do not use a simplified DDL extraction as the measured native workflow without labeling it.
- Calculate break-even N = ceil(generation_and_proof_seconds / (replay_seconds - restore_seconds)) for positive savings; account for refresh frequency, repeat runs, CI critical path and alternatives.
- Gate: meaningful speed or convenience improvement over best applicable alternative in multiple real cases, without losing structural coverage. Proposed signal: >=2x and >=15 seconds saved per bootstrap on at least two projects, or materially lower maintenance/configuration burden. Otherwise do not lead with speed.

## E2. Parameterization and portability

Hypothesis: semantic parameterization reduces manual work versus raw dumps and existing tools.
- Inventory concrete fields: database refs (including dictionary query), Kafka settings, dictionary sources/credentials, external endpoints, replication paths/macros, other supported TTL/settings. Separate visible values, hidden values, authored intent, and logical/physical topology.
- Two safe fixture profiles: source and destination. Generate, restore, compare. Add/rename objects and introduce different resource scopes. Record stable generated names, repeat idempotence, conflicts, collisions, grouped bindings, literal vs variable, explicit metadata precedence, and unknown secrets.
- Compare catalog-only and existing native migration-first behavior on equal-value placeholders, literal replacements, copied objects, rename/exchange, settings removal. Do not require exact author intent from catalog alone. Optional enrichment must reserve names before auto allocation.
- Metrics: supported fields/objects, number of manual edits and required variable values, unsafe/incorrect outcomes, explicit refusals, reproducibility. Never log credentials. Check source/target with safe isolation and no external side effects. Record any topology or version untested.
- Gate: no known silent wrong binding or leaked secret within declared guarantees; repeat generation stable; fewer manual edits than alternatives on concrete cases. If scope is too broad, reduce supported contract, not safety.

## E3. SQL check prototype and audit

Hypothesis: a small reusable SQL check runner can replace a useful subset of hard-coded rules and support different teams without changing migrators.
- Prototype outside production: query -> violation rows, pass/fail/error/not applicable, rule ID, message, object, severity. Read-only account, resource/time limits, isolated execution; SELECT alone is not a safety guarantee. Use server catalog plus minimal normalized dependency/ownership metadata only as needed.
- Port 5–10 existing representative rules (naming, settings, stream groups, dependencies, layer order, TTL, column types). Compare outputs with current Go rules on fixtures; label rules requiring migration history or runtime data separately. Quantify production LOC removed/added and complexity, including safety/metadata machinery.
- Run on real schemas, classify findings: confirmed defect with evidence, plausible risk, intentional convention, false positive, insufficient facts. Do not apply BackOffice-specific conventions as universal defaults. For every promising finding, link to an upstream schema or issue and explain consequence. No unsolicited issue creation.
- Gate: several transferable rules and useful findings in >=2 projects, with acceptable false positives; simpler maintenance than existing code. If only project-specific findings, keep opt-in rules and do not build a generic governance platform.

## E4. Regression test effectiveness (bounded)

Hypothesis: current tests help preserve existing ClickHouse behavior; not a correctness oracle for new business logic.
- Select 3–5 native MV/RMV/pipeline examples with understandable semantics and reproducible fixtures. Record baseline outputs as characterization tests; independently check a small subset of invariants.
- Apply controlled mutations of SQL (filter, aggregation, JOIN, duplicate handling, late events where applicable). Include benign changes and determinism checks. Use actual existing ModHouse test runner, not a new testing framework. Do not alter upstream projects.
- Measure killed non-equivalent mutations, missed mutations, equivalent/uncertain mutations separately, false positives on benign changes, fixtures size, preparation work (record steps and observed time), test execution cost. Baseline snapshots can preserve bugs; do not claim business correctness or market demand.
- Gate: clear regression detection at reasonable setup cost. Keep functionality optional; defer expansion unless a genuine user need appears.

## Interactive execution plan

Each iteration has a durable report/commit and a clear next action. Actions runs are external CI jobs; results can be collected in a later chat turn, not by the assistant working in the background.
1. Static candidate inventory, pin revisions and verify actual migration/bootstrap entry points, choose comparable cases and safe inputs.
2. Build benchmark harness and isolated Actions workflow, validate with a smoke case and trigger first matrix.
3. Collect E1 results, fix harness issues as necessary, report comparison and amortization; launch E2 fixtures.
4. Collect E2 results, analyze manual actions, failures, names and portability contract.
5. Implement bounded E3 SQL rule prototype and launch audits.
6. Collect E3 findings and compare against Go rules; decide which rules and metadata are justified.
7. Run E4 mutation/regression experiment on a bounded sample using existing test functionality.
8. Collect E4 and consolidate findings: evidence matrix, reproducible commands, go/no-go decisions and prioritized roadmap.

Eight planned interactive iterations, with extra turns if CI is pending, execution permissions fail, or inputs need correction; not a time estimate or guarantee. Can stop after E1/E2 if evidence is negative, or defer E4 if schema/checks need attention. Record status per experiment. No architecture implementation until evidence is reviewed.
